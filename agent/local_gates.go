package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type LocalGateServerClient struct {
	server *SchedulerServerClient
}

type controlPlaneEnvelopeTransport struct{ plane ServerControlPlane }

func NewControlPlaneEnvelopeTransport(plane ServerControlPlane) schedulerEnvelopeTransport {
	return controlPlaneEnvelopeTransport{plane: plane}
}

func (t controlPlaneEnvelopeTransport) DoServerRequest(ctx context.Context, path string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	if t.plane == nil {
		return ServerResponseEnvelope{}, errors.New("server control plane is unavailable")
	}
	return t.plane.Do(ctx, path, request)
}

type LocalGateLeaseOwner struct {
	MachineID    string `json:"machineId"`
	SessionID    string `json:"sessionId"`
	SessionEpoch uint64 `json:"sessionEpoch"`
	FenceToken   string `json:"fenceToken"`
}

type LocalGateLease struct {
	ID        string              `json:"id"`
	Owner     LocalGateLeaseOwner `json:"owner"`
	ExpiresAt int64               `json:"expiresAt"`
}

type LocalGateJob struct {
	ID             string          `json:"id"`
	Repository     string          `json:"repository"`
	HeadRepository string          `json:"headRepository"`
	PullRequest    int64           `json:"pullRequest"`
	HeadSHA        string          `json:"headSha"`
	BaseSHA        string          `json:"baseSha"`
	HeadBranch     string          `json:"headBranch"`
	BaseBranch     string          `json:"baseBranch"`
	Status         string          `json:"status"`
	Attempts       uint64          `json:"attempts"`
	CreatedAt      int64           `json:"createdAt"`
	UpdatedAt      int64           `json:"updatedAt"`
	Lease          LocalGateLease  `json:"lease"`
	Report         json.RawMessage `json:"report"`
	InstallationID int64           `json:"installationId,omitempty"`
}

type LocalGateClaimResponse struct {
	Type string        `json:"type"`
	Job  *LocalGateJob `json:"job"`
}

type LocalGateHeartbeatResponse struct {
	Type   string `json:"type"`
	Cancel bool   `json:"cancel"`
}

type LocalGateCheck struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Required bool   `json:"required"`
	Detail   string `json:"detail"`
}

type LocalGateReport struct {
	Status      string           `json:"status"`
	Summary     string           `json:"summary"`
	Checks      []LocalGateCheck `json:"checks"`
	CompletedAt int64            `json:"completedAt"`
}

var fullCommitSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
var repositorySlug = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func NewLocalGateServerClient(transport schedulerEnvelopeTransport, identity ServerMachineIdentity, fencing ServerFencingFields, revision uint64) (*LocalGateServerClient, error) {
	server, err := NewSchedulerServerClient(transport, identity, fencing, revision)
	if err != nil {
		return nil, err
	}
	return &LocalGateServerClient{server: server}, nil
}

// Claim requires the caller to persist leaseID and reuse it after an ambiguous
// transport failure. The envelope fencing fields bind every request to this session.
func (c *LocalGateServerClient) Claim(ctx context.Context, requestID, leaseID string) (LocalGateClaimResponse, error) {
	if strings.TrimSpace(leaseID) == "" {
		return LocalGateClaimResponse{}, errors.New("local gate lease ID is required")
	}
	response, err := c.server.request(ctx, requestID, LocalGatesClaimPath, map[string]any{"type": "local-gates.claim", "leaseId": leaseID})
	if err != nil {
		return LocalGateClaimResponse{}, err
	}
	var result LocalGateClaimResponse
	if err := decodeSchedulerPayload(response, &result); err != nil {
		return LocalGateClaimResponse{}, err
	}
	if result.Type != "local-gates.claim" {
		return LocalGateClaimResponse{}, errors.New("unexpected local gate claim response type")
	}
	if result.Job != nil {
		if err := result.Job.Validate(c.server.identity, c.server.fencing, leaseID); err != nil {
			return LocalGateClaimResponse{}, err
		}
	}
	return result, nil
}

func (c *LocalGateServerClient) Heartbeat(ctx context.Context, requestID, jobID, leaseID string) (LocalGateHeartbeatResponse, error) {
	if err := validateLocalGateOperation(jobID, leaseID); err != nil {
		return LocalGateHeartbeatResponse{}, err
	}
	response, err := c.server.request(ctx, requestID, LocalGatesHeartbeatPath, map[string]any{
		"type": "local-gates.heartbeat", "jobId": jobID, "leaseId": leaseID,
	})
	if err != nil {
		return LocalGateHeartbeatResponse{}, err
	}
	var result LocalGateHeartbeatResponse
	if err := decodeSchedulerPayload(response, &result); err != nil {
		return LocalGateHeartbeatResponse{}, err
	}
	if result.Type != "local-gates.heartbeat" {
		return LocalGateHeartbeatResponse{}, errors.New("unexpected local gate heartbeat response type")
	}
	return result, nil
}

func (c *LocalGateServerClient) Complete(ctx context.Context, requestID, jobID, leaseID string, report LocalGateReport) error {
	if err := validateLocalGateOperation(jobID, leaseID); err != nil {
		return err
	}
	if err := report.Validate(); err != nil {
		return err
	}
	_, err := c.server.request(ctx, requestID, LocalGatesCompletePath, map[string]any{
		"type": "local-gates.complete", "jobId": jobID, "leaseId": leaseID, "report": report,
	})
	return err
}

func validateLocalGateOperation(jobID, leaseID string) error {
	if strings.TrimSpace(jobID) == "" || strings.ContainsAny(jobID, "/?#") || strings.TrimSpace(leaseID) == "" {
		return errors.New("invalid local gate job or lease ID")
	}
	return nil
}

func (j LocalGateJob) Validate(identity ServerMachineIdentity, fencing ServerFencingFields, leaseID string) error {
	if j.ID == "" || strings.ContainsAny(j.ID, "/?#") || j.Repository == "" || !repositorySlug.MatchString(j.Repository) ||
		j.HeadRepository == "" || !repositorySlug.MatchString(j.HeadRepository) || j.PullRequest < 1 ||
		!fullCommitSHA.MatchString(j.HeadSHA) || !fullCommitSHA.MatchString(j.BaseSHA) || j.HeadBranch == "" || j.BaseBranch == "" {
		return errors.New("local gate job is incomplete or has an invalid repository revision")
	}
	if !strings.EqualFold(j.Repository, j.HeadRepository) {
		return errors.New("fork pull requests are not eligible for local gate execution")
	}
	if j.Lease.ID != leaseID || j.Lease.Owner.MachineID != identity.MachineID || j.Lease.Owner.SessionID != identity.SessionID ||
		j.Lease.Owner.SessionEpoch != fencing.SessionEpoch || j.Lease.Owner.FenceToken != fencing.FenceToken {
		return errors.New("local gate lease does not belong to the active fenced session")
	}
	if j.Lease.ExpiresAt <= time.Now().UnixMilli() || (j.Status != "claimed" && j.Status != "running") {
		return fmt.Errorf("local gate job is not leased for execution")
	}
	return nil
}

func (r LocalGateReport) Validate() error {
	if (r.Status != "passed" && r.Status != "failed" && r.Status != "cancelled") || strings.TrimSpace(r.Summary) == "" || r.CompletedAt <= 0 || len(r.Checks) == 0 {
		return errors.New("local gate report is incomplete")
	}
	seen := make(map[string]struct{}, len(r.Checks))
	for _, check := range r.Checks {
		if check.ID == "" || strings.TrimSpace(check.Detail) == "" ||
			(check.Status != "passed" && check.Status != "failed" && check.Status != "skipped" && check.Status != "cancelled") {
			return errors.New("local gate report contains an invalid check")
		}
		if _, ok := seen[check.ID]; ok {
			return fmt.Errorf("local gate report contains duplicate check %q", check.ID)
		}
		seen[check.ID] = struct{}{}
	}
	return nil
}
