// Tests that a run whose lease the server has given up is stopped, and what a job waiting behind another run shows.
package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// refusingGateServer answers every heartbeat with an error, as the server does once the lease is gone.
type refusingGateServer struct {
	fakeGateServer
	refused atomic.Int32
}

func (s *refusingGateServer) Heartbeat(context.Context, string, string, string, GateProgress) (bool, error) {
	s.refused.Add(1)
	return false, errors.New("stale lease")
}

// leaseWorker's clock stands still until the first refused heartbeat, then is `asleep` later.
func leaseWorker(server *refusingGateServer, runner LocalGateRunner, asleep time.Duration) *LocalGateWorker {
	worker := NewLocalGateWorker(server, runner)
	worker.HeartbeatEvery = 5 * time.Millisecond
	worker.now = func() time.Time {
		if server.refused.Load() > 0 {
			return time.UnixMilli(1000).Add(asleep)
		}
		return time.UnixMilli(1000)
	}
	return worker
}

func TestWorkerStopsARunWhoseLeaseIsGone(t *testing.T) {
	server := &refusingGateServer{fakeGateServer: fakeGateServer{job: &LocalGateJob{ID: "job-1"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	found, err := leaseWorker(server, fakeGateRunner{block: true}, localGateLease).RunOnce(ctx)
	if !found || !errors.Is(err, errLeaseLost) {
		t.Fatalf("found = %v, err = %v, want errLeaseLost", found, err)
	}
	if len(server.completed) != 0 {
		t.Fatalf("the server refuses a report without a lease, got %#v", server.completed)
	}
}

// slowGateRunner ends its run only after three heartbeats were refused.
type slowGateRunner struct{ server *refusingGateServer }

func (r slowGateRunner) Run(ctx context.Context, _ LocalGateJob) (LocalGateReport, error) {
	for r.server.refused.Load() < 3 {
		select {
		case <-ctx.Done():
			return LocalGateReport{}, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	return LocalGateReport{Status: "passed"}, nil
}

func TestWorkerKeepsARunThroughAnOutageShorterThanTheLease(t *testing.T) {
	server := &refusingGateServer{fakeGateServer: fakeGateServer{job: &LocalGateJob{ID: "job-1"}}}
	if _, err := leaseWorker(server, slowGateRunner{server}, localGateLease-time.Millisecond).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(server.completed) != 1 || server.completed[0].Status != "passed" {
		t.Fatalf("completed = %#v", server.completed)
	}
}

func TestAJobBehindAnotherRunOfItsRepositorySaysSo(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	runner := NewGateScriptRunner(t.TempDir(), scriptedGates(t), gatePin)
	runner.run = func(ctx context.Context, _, name string, args ...string) ([]byte, error) {
		switch {
		case strings.Join(args, " ") == "rev-parse HEAD":
			return []byte(gatePin + "\n"), nil
		case isGatesProgram(name) && toldToGo(ctx):
			entered <- struct{}{}
			<-release
			return []byte(passingOutput), nil
		}
		return nil, nil
	}
	done := make(chan error, 2)
	run := func(progress *jobProgress) {
		_, err := runner.Run(withProgress(context.Background(), progress), gateJob())
		done <- err
	}
	go run(newJobProgress())
	<-entered
	second := newJobProgress()
	go run(second)
	want := "Waiting for an earlier run of " + gateJob().Repository + " to stop"
	deadline := time.Now().Add(5 * time.Second)
	text, _ := second.Snapshot()
	for ; text != want && time.Now().Before(deadline); text, _ = second.Snapshot() {
		time.Sleep(time.Millisecond)
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if text != want {
		t.Fatalf("activity = %q, want %q", text, want)
	}
}

func TestASkippedCheckIsReportedInAStateTheServerAccepts(t *testing.T) {
	progress := newJobProgress()
	progress.Event(`{"plan":["swift-compile"]}`)
	progress.Event(`{"check":"swift-compile","state":"skipped"}`)
	if _, checks := progress.Snapshot(); len(checks) != 1 || checks[0].State != "failed" {
		t.Fatalf("checks = %#v", checks)
	}
}
