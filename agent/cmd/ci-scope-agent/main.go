package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/bootstrap"
	"github.com/forkhorizon/ci-scope/agent/controlplane"
	"github.com/forkhorizon/ci-scope/agent/owner"
	"github.com/forkhorizon/ci-scope/agent/session"
)

func main() {
	if err := run(); err != nil {
		log.Printf("ci-scope-agent stopped: %v", err)
		os.Exit(1)
	}
}

func run() error {
	config, ownerLease, err := initBootstrap()
	if err != nil {
		return err
	}
	defer func() {
		if err := ownerLease.Release(); err != nil {
			log.Printf("release owner lease: %v", err)
		}
	}()

	rootContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plane, lifecycle, info, err := initControlPlane(rootContext, config)
	if err != nil {
		return err
	}
	server, err := agent.NewSchedulerServerClient(plane, info.Identity, info.Fencing, info.Revision)
	if err != nil {
		_, _ = lifecycle.Close(context.Background())
		return err
	}
	stopGates, err := startLocalGateWorker(rootContext, server)
	if err != nil {
		_, _ = lifecycle.Close(context.Background())
		return err
	}
	return runLoop(rootContext, config, lifecycle, stopGates)
}

func initBootstrap() (bootstrap.BootstrapConfig, *owner.OwnerLease, error) {
	config, err := bootstrap.LoadBootstrapConfig(nil)
	if err != nil {
		return bootstrap.BootstrapConfig{}, nil, err
	}
	requestID, err := session.NewSessionRequestID()
	if err != nil {
		return bootstrap.BootstrapConfig{}, nil, fmt.Errorf("generate session request ID: %w", err)
	}
	config.SessionRequestID = requestID
	ownerLease, err := owner.AcquireOwnerLock(config.StateRoot, config.AgentInstanceID)
	if err != nil {
		return bootstrap.BootstrapConfig{}, nil, err
	}
	return config, ownerLease, nil
}

func initControlPlane(ctx context.Context, config bootstrap.BootstrapConfig) (*controlplane.HTTPControlPlane, *session.SessionLifecycle, session.SessionInfo, error) {
	plane, err := controlplane.NewHTTPControlPlane(config.ControlPlaneURL, &http.Client{Timeout: config.HTTPTimeout}, config.CredentialProof)
	if err != nil {
		return nil, nil, session.SessionInfo{}, err
	}
	if config.EnrollmentToken != "" {
		if err := enrollDevice(ctx, plane, config); err != nil {
			return nil, nil, session.SessionInfo{}, err
		}
	}
	lifecycle, err := session.NewSessionLifecycle(plane, session.SessionLifecycleConfig{
		MachineID: config.MachineID, BootID: config.BootID, AgentInstanceID: config.AgentInstanceID,
		CredentialID: config.CredentialID, SessionRequestID: config.SessionRequestID, ShadowToken: config.ShadowToken,
	})
	if err != nil {
		return nil, nil, session.SessionInfo{}, err
	}
	openContext, cancelOpen := context.WithTimeout(ctx, config.HTTPTimeout)
	info, err := lifecycle.Open(openContext)
	cancelOpen()
	if err != nil {
		return nil, nil, session.SessionInfo{}, err
	}
	return plane, lifecycle, info, nil
}

func enrollDevice(ctx context.Context, plane *controlplane.HTTPControlPlane, config bootstrap.BootstrapConfig) error {
	enrollmentContext, cancel := context.WithTimeout(ctx, config.HTTPTimeout)
	defer cancel()
	_, err := agent.EnrollDevice(enrollmentContext, plane, agent.EnrollmentConfig{
		Token: config.EnrollmentToken, DeviceSecret: config.DeviceSecret, CredentialID: config.CredentialID,
		MachineID: config.MachineID, BootID: config.BootID, AgentInstanceID: config.AgentInstanceID,
		SessionRequestID: config.SessionRequestID, SessionID: config.SessionRequestID,
		PoolIdentity: config.PoolIdentity, IssuerSecret: config.EnrollmentIssuer,
	})
	return err
}

const gateStopGrace = 5 * time.Second

// stopWithin runs stop and returns when it finishes or after limit, whichever comes first.
func stopWithin(stop func(), limit time.Duration) {
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
		log.Printf("local gate worker still stopping after %s; closing the session anyway", limit)
	}
}

// shutdown stops the gate worker first, so a report already in flight (or a server-cancel report) is sent while
// the session is open, then closes the session. The wait is capped so launchd's 20 s exit timeout leaves room for Close.
func shutdown(stopGates func(), limit time.Duration, closeSession func() error) error {
	stopWithin(stopGates, limit)
	if err := closeSession(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func runLoop(ctx context.Context, config bootstrap.BootstrapConfig, lifecycle *session.SessionLifecycle, stopGates func()) error {
	ticker := time.NewTicker(config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return shutdown(stopGates, gateStopGrace, func() error {
				closeContext, cancelClose := context.WithTimeout(context.Background(), config.HTTPTimeout)
				defer cancelClose()
				_, err := lifecycle.Close(closeContext)
				return err
			})
		case <-ticker.C:
			if machinePause.Quiet() {
				// The lid is closed: no call at all. Sessions do not go stale on the server.
				continue
			}
			heartbeatContext, cancel := context.WithTimeout(ctx, config.HTTPTimeout)
			if _, err := lifecycle.Heartbeat(heartbeatContext); err != nil && !machinePause.Quiet() {
				log.Printf("session heartbeat failed: %v", err)
			}
			cancel()
		}
	}
}
