// Tests the whole agent against a fake server: which calls it makes while the Mac works, is paused and has its lid closed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/bootstrap"
	"github.com/forkhorizon/ci-scope/agent/controlplane"
	"github.com/forkhorizon/ci-scope/agent/machine"
	"github.com/forkhorizon/ci-scope/agent/protocol"
	"github.com/forkhorizon/ci-scope/agent/session"
)

// quietServer counts the calls by the last part of their path; its queues are empty.
type quietServer struct {
	mu    sync.Mutex
	down  bool
	calls map[string]int
}

func (s *quietServer) RoundTrip(request *http.Request) (*http.Response, error) {
	var envelope protocol.ServerRequestEnvelope
	if err := json.NewDecoder(request.Body).Decode(&envelope); err != nil {
		return nil, err
	}
	var sent struct{ Type, SessionID, Reason string }
	if err := json.Unmarshal(envelope.Payload, &sent); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := path.Base(path.Dir(request.URL.Path)) + "/" + path.Base(request.URL.Path)
	if strings.HasSuffix(name, "/heartbeat") {
		name = "session heartbeat"
	}
	s.calls[strings.TrimSpace(name+" "+sent.Reason)]++
	if s.down {
		return nil, errors.New("no such host")
	}
	payload, _ := json.Marshal(map[string]any{"sessionId": sent.SessionID, "sessionEpoch": 1, "fenceToken": "f", "job": nil})
	body, _ := json.Marshal(protocol.ServerResponseEnvelope{ProtocolVersion: protocol.ServerProtocolVersion, RequestID: envelope.RequestID, OperationID: "o", Outcome: "completed", Payload: payload})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
}

func (s *quietServer) taken() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = map[string]int{}
	return calls
}

// steeredSource delivers what the test sends, and the last reading again before it gets old.
type steeredSource chan machine.Signals

func (c steeredSource) Run(ctx context.Context, deliver func(machine.Signals)) error {
	var last machine.Signals
	for {
		select {
		case <-ctx.Done():
			return nil
		case last = <-c:
		case <-time.After(30 * time.Second):
		}
		if last != (machine.Signals{}) {
			last.At = machine.Now()
			deliver(last)
		}
	}
}

func TestTheAgentIsSilentWithTheLidClosedAndOnlyThen(t *testing.T) {
	open := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal}
	useMachine(t, open)
	server := &quietServer{calls: map[string]int{}}
	config := bootstrap.BootstrapConfig{HeartbeatInterval: 15 * time.Second, HTTPTimeout: 10 * time.Second}
	plane, err := controlplane.NewHTTPControlPlane("https://ci.example", &http.Client{Transport: server}, "proof")
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := session.NewSessionLifecycle(plane, session.SessionLifecycleConfig{MachineID: "m", BootID: "b", AgentInstanceID: "a", CredentialID: "c", SessionRequestID: "r", ShadowToken: "s"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := lifecycle.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client, err := agent.NewSchedulerServerClient(plane, info.Identity, info.Fencing, info.Revision)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		var logged bytes.Buffer
		log.SetOutput(&logged)
		source := make(steeredSource)
		newSource = func() machine.Source { return source }
		ctx, cancel := context.WithCancel(t.Context())
		stop, err := startLocalGateWorker(ctx, client)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- runLoop(ctx, config, lifecycle, stop) }()
		pass := func(signals machine.Signals, d time.Duration) map[string]int {
			server.taken()
			source <- signals
			time.Sleep(d)
			synctest.Wait()
			return server.taken()
		}
		if calls := pass(open, time.Minute); calls["local-gates/state"] != 1 || calls["local-gates/claim"] == 0 || calls["releases/claim"] == 0 || calls["session heartbeat"] < 3 {
			t.Errorf("calls with the lid open: %v", calls)
		}
		low := open
		low.Power, low.BatteryPercent = machine.PowerBattery, 20
		if calls := pass(low, time.Minute); len(calls) != 2 || calls["local-gates/state battery"] != 1 || calls["session heartbeat"] < 3 {
			t.Errorf("calls on a low battery: %v", calls)
		}
		closed := low
		closed.Lid = machine.LidClosed
		server.mu.Lock()
		server.down = true
		server.mu.Unlock()
		logged.Reset()
		// The odd seconds: the release loop asks every 15 s, and must not wait for that when the lid opens.
		if calls := pass(closed, 6*time.Hour+7*time.Second); !maps.Equal(calls, map[string]int{"local-gates/state lid-closed": 1}) {
			t.Errorf("calls with the lid closed: %v", calls)
		}
		lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "paused (lid-closed)") || !strings.Contains(lines[1], "lid closed: 0 job(s) given back, server told: no") {
			t.Errorf("log with the lid closed:\n%s", logged.String())
		}
		server.mu.Lock()
		server.down = false
		server.mu.Unlock()
		if calls := pass(open, time.Second); calls["local-gates/state"] != 1 || calls["local-gates/claim"] == 0 || calls["releases/claim"] == 0 {
			t.Errorf("calls a second after the lid opened: %v", calls)
		}
		if calls := pass(open, time.Minute); calls["session heartbeat"] < 3 {
			t.Errorf("calls after the lid opened: %v", calls)
		}
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	})
}
