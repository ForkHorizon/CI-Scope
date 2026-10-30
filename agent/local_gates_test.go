package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type localGateTestTransport struct {
	path    string
	request ServerRequestEnvelope
	result  any
}

func (p *localGateTestTransport) DoServerRequest(_ context.Context, path string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	p.path, p.request = path, request
	payload, err := json.Marshal(p.result)
	if err != nil {
		return ServerResponseEnvelope{}, err
	}
	return ServerResponseEnvelope{
		ProtocolVersion: ServerProtocolVersion, RequestID: request.RequestID, OperationID: "op-1",
		Outcome: "accepted", Payload: payload,
	}, nil
}

func TestLocalGateClaimUsesAuthenticatedEnvelopeAndRejectsFork(t *testing.T) {
	identity := ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"}
	fencing := ServerFencingFields{SessionEpoch: 7, FenceToken: "fence-7"}
	transport := &localGateTestTransport{result: map[string]any{
		"type": "local-gates.claim",
		"job": map[string]any{
			"id": "job-1", "repository": "ForkHorizon/project", "headRepository": "contributor/project",
			"pullRequest": 4, "headSha": strings.Repeat("a", 40), "baseSha": strings.Repeat("b", 40),
			"headBranch": "change", "baseBranch": "main", "status": "claimed",
			"lease": map[string]any{"id": "lease-1", "owner": map[string]any{
				"machineId": "machine-1", "sessionId": "session-1", "sessionEpoch": 7, "fenceToken": "fence-7",
			}, "expiresAt": time.Now().Add(time.Hour).UnixMilli()},
		},
	}}
	client, err := NewLocalGateServerClient(transport, identity, fencing, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Claim(context.Background(), "claim-1", "lease-1")
	if err == nil || !strings.Contains(err.Error(), "fork") {
		t.Fatalf("fork claim error = %v, want fail-closed fork error", err)
	}
	if transport.path != LocalGatesClaimPath {
		t.Fatalf("path = %q", transport.path)
	}
	if transport.request.Identity != identity || transport.request.Fencing.SessionEpoch != fencing.SessionEpoch || transport.request.Fencing.FenceToken != fencing.FenceToken {
		t.Fatalf("request missing active session identity/fencing: %+v", transport.request)
	}
	var payload map[string]string
	if err := json.Unmarshal(transport.request.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["type"] != "local-gates.claim" || payload["leaseId"] != "lease-1" {
		t.Fatalf("claim payload = %#v", payload)
	}
}

func TestLocalGateJobRequiresMatchingFencedLeaseAndImmutableSHAs(t *testing.T) {
	identity := ServerMachineIdentity{MachineID: "machine-1", SessionID: "session-1"}
	fencing := ServerFencingFields{SessionEpoch: 2, FenceToken: "fence"}
	job := LocalGateJob{
		ID: "job", Repository: "ForkHorizon/project", HeadRepository: "forkhorizon/PROJECT", PullRequest: 3,
		HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), HeadBranch: "topic", BaseBranch: "main", Status: "claimed",
		Lease: LocalGateLease{ID: "lease", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Owner: LocalGateLeaseOwner{MachineID: identity.MachineID, SessionID: identity.SessionID, SessionEpoch: fencing.SessionEpoch, FenceToken: fencing.FenceToken}},
	}
	if err := job.Validate(identity, fencing, "lease"); err != nil {
		t.Fatalf("same-repository claim rejected: %v", err)
	}
	job.Lease.Owner.SessionEpoch++
	if err := job.Validate(identity, fencing, "lease"); err == nil {
		t.Fatal("stale session lease was accepted")
	}
	job.Lease.Owner.SessionEpoch--
	job.BaseSHA = "main"
	if err := job.Validate(identity, fencing, "lease"); err == nil {
		t.Fatal("mutable base ref was accepted")
	}
}

func TestLocalGateReportValidation(t *testing.T) {
	report := LocalGateReport{Status: "failed", Summary: "one required check failed", CompletedAt: 123, Checks: []LocalGateCheck{
		{ID: "lint", Status: "failed", Required: true, Detail: "ruff returned non-zero"},
		{ID: "tests", Status: "skipped", Required: true, Detail: "dependency failed"},
	}}
	if err := report.Validate(); err != nil {
		t.Fatalf("valid report rejected: %v", err)
	}
	report.Checks = append(report.Checks, report.Checks[0])
	if err := report.Validate(); err == nil {
		t.Fatal("duplicate result IDs were accepted")
	}
}

func TestLocalGateHeartbeatAndCompleteUseProtocolContracts(t *testing.T) {
	identity := ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"}
	fencing := ServerFencingFields{SessionEpoch: 4, FenceToken: "fence-4"}
	transport := &localGateTestTransport{result: map[string]any{"type": "local-gates.heartbeat", "cancel": true}}
	client, err := NewLocalGateServerClient(transport, identity, fencing, 0)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatResult, err := client.Heartbeat(context.Background(), "heartbeat-1", "job-1", "lease-1")
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if !heartbeatResult.Cancel {
		t.Fatal("heartbeat cancellation response was dropped")
	}
	if transport.path != LocalGatesHeartbeatPath || transport.request.RequestID != "heartbeat-1" {
		t.Fatalf("heartbeat route/request = %q / %q", transport.path, transport.request.RequestID)
	}
	var heartbeat map[string]string
	if err := json.Unmarshal(transport.request.Payload, &heartbeat); err != nil {
		t.Fatal(err)
	}
	if heartbeat["type"] != "local-gates.heartbeat" || heartbeat["jobId"] != "job-1" || heartbeat["leaseId"] != "lease-1" {
		t.Fatalf("heartbeat payload = %#v", heartbeat)
	}

	report := LocalGateReport{Status: "passed", Summary: "all required gates passed", CompletedAt: 1710000000123, Checks: []LocalGateCheck{
		{ID: "lint", Status: "passed", Required: true, Detail: "ok"},
	}}
	if err := client.Complete(context.Background(), "complete-1", "job-1", "lease-1", report); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if transport.path != LocalGatesCompletePath || transport.request.RequestID != "complete-1" {
		t.Fatalf("complete route/request = %q / %q", transport.path, transport.request.RequestID)
	}
	var complete struct {
		Type    string          `json:"type"`
		JobID   string          `json:"jobId"`
		LeaseID string          `json:"leaseId"`
		Report  LocalGateReport `json:"report"`
	}
	if err := json.Unmarshal(transport.request.Payload, &complete); err != nil {
		t.Fatal(err)
	}
	if complete.Type != "local-gates.complete" || complete.JobID != "job-1" || complete.LeaseID != "lease-1" || complete.Report.CompletedAt != report.CompletedAt {
		t.Fatalf("complete payload = %+v", complete)
	}
}
