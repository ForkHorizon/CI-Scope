package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type localGateWorkerTransport struct {
	mu         sync.Mutex
	requests   []ServerRequestEnvelope
	paths      []string
	claimCalls int
	job        LocalGateJob
	heartbeats chan struct{}
	cancelRun  bool
}

func (p *localGateWorkerTransport) DoServerRequest(_ context.Context, path string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, request)
	p.paths = append(p.paths, path)
	var payload map[string]any
	if err := json.Unmarshal(request.Payload, &payload); err != nil {
		return ServerResponseEnvelope{}, err
	}
	response := ServerResponseEnvelope{ProtocolVersion: ServerProtocolVersion, RequestID: request.RequestID, OperationID: "op", Outcome: "accepted"}
	switch payload["type"] {
	case "local-gates.claim":
		p.claimCalls++
		if p.claimCalls == 1 {
			return ServerResponseEnvelope{}, errors.New("simulated lost claim response")
		}
		data, err := json.Marshal(LocalGateClaimResponse{Type: "local-gates.claim", Job: &p.job})
		if err != nil {
			return ServerResponseEnvelope{}, err
		}
		response.Payload = data
	case "local-gates.heartbeat":
		data, err := json.Marshal(LocalGateHeartbeatResponse{Type: "local-gates.heartbeat", Cancel: p.cancelRun})
		if err != nil {
			return ServerResponseEnvelope{}, err
		}
		response.Payload = data
		select {
		case p.heartbeats <- struct{}{}:
		default:
		}
	default:
		response.Payload = json.RawMessage(`{"type":"local-gates.updated"}`)
	}
	return response, nil
}

type heartbeatWaitingExecutor struct{ heartbeats <-chan struct{} }

func (e heartbeatWaitingExecutor) Execute(ctx context.Context, _ LocalGateJob) LocalGateReport {
	select {
	case <-e.heartbeats:
	case <-ctx.Done():
	}
	return LocalGateReport{Status: "passed", Summary: "passed", CompletedAt: time.Now().UnixMilli(), Checks: []LocalGateCheck{{ID: "lint", Status: "passed", Required: true, Detail: "ok"}}}
}

type cancelledOnlyExecutor struct{}

func (cancelledOnlyExecutor) Execute(ctx context.Context, _ LocalGateJob) LocalGateReport {
	<-ctx.Done()
	return LocalGateReport{Status: "cancelled", Summary: "cancelled", CompletedAt: time.Now().UnixMilli(), Checks: []LocalGateCheck{{ID: "executor", Status: "cancelled", Required: true, Detail: "cancelled"}}}
}

func TestLocalGateWorkerReusesStableLeaseAfterAmbiguousClaim(t *testing.T) {
	store, err := OpenSQLiteStore(t.TempDir() + "/agent.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	identity := ServerMachineIdentity{MachineID: "machine", BootID: "boot", AgentInstanceID: "agent", SessionID: "session"}
	fencing := ServerFencingFields{SessionEpoch: 5, FenceToken: "fence"}
	transport := &localGateWorkerTransport{
		heartbeats: make(chan struct{}, 1),
		job: LocalGateJob{
			ID: "job", Repository: "ForkHorizon/project", HeadRepository: "ForkHorizon/project", PullRequest: 2,
			HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), HeadBranch: "topic", BaseBranch: "main", Status: "claimed",
			Lease: LocalGateLease{ID: "", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Owner: LocalGateLeaseOwner{MachineID: identity.MachineID, SessionID: identity.SessionID, SessionEpoch: fencing.SessionEpoch, FenceToken: fencing.FenceToken}},
		},
	}
	worker, err := NewLocalGateWorker(transport, identity, fencing, 0, store, heartbeatWaitingExecutor{heartbeats: transport.heartbeats}, time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(context.Background()); err == nil {
		t.Fatal("lost claim response unexpectedly succeeded")
	}
	leaseID, err := store.GetMetadata(context.Background(), localGateLeaseMetadataKey)
	if err != nil || leaseID == "" {
		t.Fatalf("persisted lease ID = %q, err = %v", leaseID, err)
	}
	transport.job.Lease.ID = leaseID
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if transport.claimCalls != 2 || len(transport.requests) < 4 {
		t.Fatalf("claim calls/request count = %d/%d", transport.claimCalls, len(transport.requests))
	}
	for _, request := range transport.requests[:2] {
		if request.RequestID != leaseID {
			t.Fatalf("claim request ID changed across retry: %q != %q", request.RequestID, leaseID)
		}
		var body map[string]string
		if err := json.Unmarshal(request.Payload, &body); err != nil || body["leaseId"] != leaseID {
			t.Fatalf("claim lease ID changed across retry: %#v, %v", body, err)
		}
	}
	if transport.paths[0] != LocalGatesClaimPath || transport.paths[len(transport.paths)-1] != LocalGatesCompletePath {
		t.Fatalf("unexpected request paths: %v", transport.paths)
	}
	if value, err := store.GetMetadata(context.Background(), localGateLeaseMetadataKey); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	} else if err == nil && value != "" {
		t.Fatalf("completed lease was not cleared: %q", value)
	}
}

func TestLocalGateWorkerCancelsExecutorWhenServerRequestsIt(t *testing.T) {
	store, err := OpenSQLiteStore(t.TempDir() + "/agent.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	identity := ServerMachineIdentity{MachineID: "machine", BootID: "boot", AgentInstanceID: "agent", SessionID: "session"}
	fencing := ServerFencingFields{SessionEpoch: 5, FenceToken: "fence"}
	transport := &localGateWorkerTransport{heartbeats: make(chan struct{}, 1), cancelRun: true, job: LocalGateJob{
		ID: "job", Repository: "ForkHorizon/project", HeadRepository: "ForkHorizon/project", PullRequest: 2,
		HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), HeadBranch: "topic", BaseBranch: "main", Status: "claimed",
		Lease: LocalGateLease{ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Owner: LocalGateLeaseOwner{MachineID: identity.MachineID, SessionID: identity.SessionID, SessionEpoch: fencing.SessionEpoch, FenceToken: fencing.FenceToken}},
	}}
	worker, err := NewLocalGateWorker(transport, identity, fencing, 0, store, cancelledOnlyExecutor{}, time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(context.Background()); err == nil {
		t.Fatal("lost initial claim response unexpectedly succeeded")
	}
	leaseID, err := store.GetMetadata(context.Background(), localGateLeaseMetadataKey)
	if err != nil {
		t.Fatal(err)
	}
	transport.job.Lease.ID = leaseID
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce after server cancellation: %v", err)
	}
	var completion LocalGateReport
	if err := json.Unmarshal(transport.requests[len(transport.requests)-1].Payload, &struct {
		Report *LocalGateReport `json:"report"`
	}{Report: &completion}); err != nil {
		t.Fatal(err)
	}
	if completion.Status != "cancelled" {
		t.Fatalf("completion status = %q, want cancelled", completion.Status)
	}
}
