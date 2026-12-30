// Tests that the workers the agent runs are given the lid check.
package main

import (
	"bytes"
	"context"
	"log"
	"runtime/debug"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
)

func TestTheAgentsWorkersShareOneLidCheck(t *testing.T) {
	made, asked := 0, 0
	newLidCheck = func() func(context.Context) (bool, string) {
		made++
		return func(context.Context) (bool, string) { asked++; return false, "closed" }
	}
	t.Cleanup(func() { newLidCheck = agent.NewLidGate })
	// The clients are nil: a claim sent in spite of the closed lid would panic.
	gates, releases := newWorkers(nil, nil, nil, t.TempDir())
	if gates.MayClaim == nil || releases.MayClaim == nil {
		t.Fatalf("lid check set: gates %v, releases %v; want both", gates.MayClaim != nil, releases.MayClaim != nil)
	}
	for name, runOnce := range map[string]func(context.Context) (bool, error){"gates": gates.RunOnce, "releases": releases.RunOnce} {
		if found, err := runOnce(context.Background()); found || err != nil {
			t.Fatalf("%s: found = %v, err = %v", name, found, err)
		}
	}
	if made != 1 || asked != 2 {
		t.Fatalf("made %d lid checks, asked %d times; want 1 and 2", made, asked)
	}
}

func TestTheStartedAgentAsksForTheLidAndClaimsNothingWhileItIsClosed(t *testing.T) {
	for _, name := range []string{envGatesRoot, envGatesSHA, envGateWorkspace} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv(envGateParallel, "1")
	asked, swept := make(chan string), 0
	ctx, cancel := context.WithCancel(context.Background())
	newLidCheck = func() func(context.Context) (bool, string) {
		return func(ctx context.Context) (bool, string) {
			// Both workers share this check, so the call stack tells which one asks.
			asker := "unknown"
			for _, worker := range []string{"LocalGateWorker", "ReleaseWorker"} {
				if bytes.Contains(debug.Stack(), []byte("(*"+worker+").Loop")) {
					asker = worker
				}
			}
			select {
			case asked <- asker:
			case <-ctx.Done():
			}
			return false, "closed"
		}
	}
	sweepJobTemp = func() { swept++ }
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() {
		cancel()
		newLidCheck, sweepJobTemp = agent.NewLidGate, agent.SweepJobTemp
		log.SetOutput(previous)
	})
	// The empty client has no identity, so a claim fails before any network and the loop logs that error.
	stop, err := startLocalGateWorker(ctx, &agent.SchedulerServerClient{})
	if err != nil {
		t.Fatal(err)
	}
	limit := time.After(5 * time.Minute)
	askers := map[string]bool{}
	for waiting := true; waiting && (!askers["LocalGateWorker"] || !askers["ReleaseWorker"]); {
		select {
		case asker := <-asked:
			askers[asker] = true
		case <-limit:
			waiting = false
		}
	}
	stop()
	if len(askers) != 2 || swept != 1 || logged.Len() != 0 {
		t.Fatalf("asked by %v (want both workers), swept %d times (want 1), logged %q (want no claim error)", askers, swept, logged.String())
	}
}
