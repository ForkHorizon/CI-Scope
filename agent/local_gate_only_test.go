// Tests for what the agent keeps once the GitHub runner path is gone.
package agent

import (
	"context"
	"testing"
)

type revisionRetryPlane struct{ requests []ServerRequestEnvelope }

func (p *revisionRetryPlane) DoServerRequest(_ context.Context, _ string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	p.requests = append(p.requests, request)
	if len(p.requests) == 1 {
		return ServerResponseEnvelope{Outcome: "rejected", Error: &ServerProtocolError{Code: "invalid_request"}}, nil
	}
	return ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{"type": "local-gates.complete"})}, nil
}

func TestLocalGateCompleteRetriesOnceWithoutStaleRevisionFence(t *testing.T) {
	plane := &revisionRetryPlane{}
	server, err := NewSchedulerServerClient(plane,
		ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"},
		ServerFencingFields{SessionEpoch: 1, FenceToken: "fence-1"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewLocalGateClient(server)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Complete(context.Background(), "job-1", "lease-1", LocalGateReport{}); err != nil {
		t.Fatal(err)
	}
	if len(plane.requests) != 2 {
		t.Fatalf("request count = %d, want one retry", len(plane.requests))
	}
	if plane.requests[0].Fencing.ExpectedServerRevision == nil || *plane.requests[0].Fencing.ExpectedServerRevision != 3 {
		t.Fatal("first request did not carry the known revision")
	}
	if plane.requests[1].Fencing.ExpectedServerRevision != nil {
		t.Fatal("retry kept the stale revision fence")
	}
	if plane.requests[0].RequestID != plane.requests[1].RequestID {
		t.Fatal("retry changed the request ID, so it is no longer idempotent")
	}
}

func TestLoadBootstrapConfigNeedsNoSocketOrRunnerSettings(t *testing.T) {
	env := map[string]string{
		"CI_SCOPE_CONTROL_PLANE_URL": "https://example.test",
		"CI_SCOPE_CREDENTIAL_PROOF":  "proof",
		"CI_SCOPE_V2_SHADOW_TOKEN":   "shadow",
		"CI_SCOPE_MACHINE_ID":        "machine", "CI_SCOPE_BOOT_ID": "boot", "CI_SCOPE_AGENT_INSTANCE_ID": "agent",
		"CI_SCOPE_CREDENTIAL_ID": "credential", "CI_SCOPE_SESSION_REQUEST_ID": "request",
		"CI_SCOPE_STATE_ROOT": "/tmp/ci-scope/state",
	}
	config, err := LoadBootstrapConfig(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("config without CI_SCOPE_SOCKET_PATH or CI_SCOPE_RUNNER_* rejected: %v", err)
	}
	if config.StateRoot != "/tmp/ci-scope/state" {
		t.Fatalf("state root = %q", config.StateRoot)
	}
}

type revisionEchoPlane struct {
	requests []ServerRequestEnvelope
	revision uint64
}

func (p *revisionEchoPlane) DoServerRequest(_ context.Context, _ string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	p.requests = append(p.requests, request)
	return ServerResponseEnvelope{Outcome: "completed", ServerRevision: p.revision,
		Payload: mustJSON(map[string]any{"type": "local-gates.heartbeat", "cancel": false})}, nil
}

func TestLocalGateRequestsFenceOnTheRevisionLearnedFromTheLastResponse(t *testing.T) {
	plane := &revisionEchoPlane{revision: 9}
	server, err := NewSchedulerServerClient(plane,
		ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"},
		ServerFencingFields{SessionEpoch: 1, FenceToken: "fence-1"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewLocalGateClient(server)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"hb-1", "hb-2"} {
		if _, err := client.Heartbeat(context.Background(), id, "job-1", "lease-1", GateProgress{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := *plane.requests[0].Fencing.ExpectedServerRevision; got != 3 {
		t.Fatalf("first fence = %d, want the session's revision 3", got)
	}
	if got := *plane.requests[1].Fencing.ExpectedServerRevision; got != 9 {
		t.Fatalf("second fence = %d, want 9 from the previous response", got)
	}
}
