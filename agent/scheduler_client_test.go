// Tests for the scheduler client's revision fence: one retry without a stale fence, then the revision from the last response.
package agent

import (
	"context"
	"testing"

	"github.com/forkhorizon/ci-scope/agent/protocol"
)

type revisionRetryPlane struct {
	requests []protocol.ServerRequestEnvelope
}

func (p *revisionRetryPlane) DoServerRequest(_ context.Context, _ string, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	p.requests = append(p.requests, request)
	if len(p.requests) == 1 {
		return protocol.ServerResponseEnvelope{Outcome: "rejected", Error: &protocol.ServerProtocolError{Code: "invalid_request"}}, nil
	}
	return protocol.ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{"type": "local-gates.complete"})}, nil
}

func TestLocalGateCompleteRetriesOnceWithoutStaleRevisionFence(t *testing.T) {
	plane := &revisionRetryPlane{}
	server, err := NewSchedulerServerClient(plane,
		protocol.ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"},
		protocol.ServerFencingFields{SessionEpoch: 1, FenceToken: "fence-1"}, 3)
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

type revisionEchoPlane struct {
	requests []protocol.ServerRequestEnvelope
	revision uint64
}

func (p *revisionEchoPlane) DoServerRequest(_ context.Context, _ string, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	p.requests = append(p.requests, request)
	return protocol.ServerResponseEnvelope{Outcome: "completed", ServerRevision: p.revision,
		Payload: mustJSON(map[string]any{"type": "local-gates.heartbeat", "cancel": false})}, nil
}

func TestLocalGateRequestsFenceOnTheRevisionLearnedFromTheLastResponse(t *testing.T) {
	plane := &revisionEchoPlane{revision: 9}
	server, err := NewSchedulerServerClient(plane,
		protocol.ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"},
		protocol.ServerFencingFields{SessionEpoch: 1, FenceToken: "fence-1"}, 3)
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
