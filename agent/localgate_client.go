// Client for the server's local gate queue: claim, heartbeat, complete, give back, and the state of this Mac.
package agent

import (
	"context"
	"errors"

	"github.com/forkhorizon/ci-scope/agent/machine"
	"github.com/forkhorizon/ci-scope/agent/protocol"
)

const (
	LocalGateClaimPath     = "/api/ci/v2/local-gates/claim"
	LocalGateHeartbeatPath = "/api/ci/v2/local-gates/heartbeat"
	LocalGateCompletePath  = "/api/ci/v2/local-gates/complete"
	LocalGateReleasePath   = "/api/ci/v2/local-gates/release"
	LocalGateStatePath     = "/api/ci/v2/local-gates/state"
)

// LocalGateClient talks to the server's local gate queue through the signed session transport.
type LocalGateClient struct {
	server *SchedulerServerClient
}

func NewLocalGateClient(server *SchedulerServerClient) (*LocalGateClient, error) {
	if server == nil {
		return nil, errors.New("local gate client needs a scheduler server client")
	}
	return &LocalGateClient{server: server}, nil
}

// Claim asks for the next queued job. The lease ID is chosen by the caller and doubles as the request ID,
// so a retried claim is idempotent on the server. A nil job means the queue is empty or busy.
func (c *LocalGateClient) Claim(ctx context.Context, leaseID string) (*LocalGateJob, error) {
	return c.ClaimWith(ctx, leaseID, nil)
}

// ClaimWith is Claim for a device that declares the tools it has (for example xcode), so the server
// only hands it jobs it can run.
func (c *LocalGateClient) ClaimWith(ctx context.Context, leaseID string, capabilities []string) (*LocalGateJob, error) {
	payload := map[string]any{"type": "local-gates.claim", "leaseId": leaseID}
	if len(capabilities) > 0 {
		payload["capabilities"] = capabilities
	}
	response, err := c.server.request(ctx, "local-gate-claim."+leaseID, LocalGateClaimPath, payload)
	if err != nil {
		return nil, err
	}
	var result struct {
		Job *LocalGateJob `json:"job"`
	}
	if err := decodeSchedulerPayload(response, &result); err != nil {
		return nil, err
	}
	return result.Job, nil
}

// GateProgress is what a heartbeat reports: the job's activity line and each gate's progress.
type GateProgress struct {
	Activity string
	Checks   []CheckProgress
}

// Heartbeat extends the lease, tells the server what each gate is doing now, and reports whether the run should stop.
func (c *LocalGateClient) Heartbeat(ctx context.Context, requestID, jobID, leaseID string, progress GateProgress) (bool, error) {
	payload := map[string]any{"type": "local-gates.heartbeat", "jobId": jobID, "leaseId": leaseID}
	if progress.Activity != "" {
		payload["activity"] = progress.Activity
	}
	if len(progress.Checks) > 0 {
		payload["progress"] = progress.Checks
	}
	response, err := c.server.request(ctx, requestID, LocalGateHeartbeatPath, payload)
	if err != nil {
		return false, err
	}
	var result struct {
		Cancel bool `json:"cancel"`
	}
	if err := decodeSchedulerPayload(response, &result); err != nil {
		return false, err
	}
	return result.Cancel, nil
}

// Complete publishes the report; the stable request ID makes a retry harmless.
func (c *LocalGateClient) Complete(ctx context.Context, jobID, leaseID string, report LocalGateReport) error {
	_, err := c.server.request(ctx, "local-gate-complete."+leaseID, LocalGateCompletePath, map[string]any{
		"type": "local-gates.complete", "jobId": jobID, "leaseId": leaseID, "report": report,
	})
	return err
}

// errRouteMissing is the answer of a server older than the route.
var errRouteMissing = errors.New("the server does not have this route")

// Release gives a stopped job back to the queue; false means the job was no longer this lease's.
func (c *LocalGateClient) Release(ctx context.Context, jobID, leaseID string, reason machine.Reason) (bool, error) {
	response, err := c.server.request(ctx, "local-gate-release."+leaseID, LocalGateReleasePath, map[string]any{
		"type": "local-gates.release", "jobId": jobID, "leaseId": leaseID, "reason": string(reason),
	})
	if err != nil {
		return false, orRouteMissing(response, err)
	}
	var result struct {
		Released bool `json:"released"`
	}
	err = decodeSchedulerPayload(response, &result)
	return result.Released, err
}

// ReportState tells the server why this Mac is paused, or, with an empty reason, that it takes jobs.
func (c *LocalGateClient) ReportState(ctx context.Context, paused machine.Reason) error {
	requestID, err := newSchedulerRequestID("local-gate-state")
	if err != nil {
		return err
	}
	payload := map[string]any{"type": "local-gates.state", "state": "ready"}
	if paused != machine.ReasonNone {
		payload["state"], payload["reason"] = "paused", string(paused)
	}
	response, err := c.server.request(ctx, requestID, LocalGateStatePath, payload)
	return orRouteMissing(response, err)
}

// orRouteMissing knows an older server by its answer to an unknown route: 401 or 404 with a body that is no envelope.
func orRouteMissing(response protocol.ServerResponseEnvelope, err error) error {
	if err != nil && response.Error != nil && (response.Error.Code == "http_401" || response.Error.Code == "http_404") {
		return errRouteMissing
	}
	return err
}
