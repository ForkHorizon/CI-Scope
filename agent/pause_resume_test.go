// Tests a pause that is shorter than what was going on when it began, and one that comes together with a shutdown.
package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

func TestAClaimThatOutlivesAShortPauseIsNotCut(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		hold := claimsHeld(f)
		f.pause(machine.ReasonBattery)
		f.pass(time.Second)
		f.work()
		f.pass(2 * pauseCallLimit)
		if n := count(f.taken(), "claim"); n != 0 {
			t.Fatalf("%d claims were sent again, so the first ones were cut", n)
		}
		close(hold)
		f.pass(0)
		if jobs := f.runner.jobs(); len(jobs) != 1 {
			t.Fatalf("started %v; the claim that leased the job was cut\n%s", jobs, f.logged.String())
		}
	})
}

func TestAClaimThatFailsAfterAShortPauseIsRepeatedAtOnce(t *testing.T) {
	pauseTest(t, nil, false, func(f *pauseFixture) {
		f.with(failAll)
		f.work()
		f.pass(5 * time.Minute) // the wait after an error is at its longest
		hold := make(chan struct{})
		f.with(func(s *pauseTestServer) { s.hold["claim"] = hold })
		f.taken()
		f.pass(localGateRetryWait)
		if n := count(f.taken(), "claim"); n != 2 {
			t.Fatalf("%d claims hang, want 2", n)
		}
		f.pause(machine.ReasonBattery)
		f.pass(time.Second)
		f.work()
		f.taken()
		close(hold)
		f.pass(0)
		if n := count(f.taken(), "claim"); n != 2 {
			t.Fatalf("%d claims at once after the failed ones, want 2", n)
		}
		f.pass(localGateRetryFirst)
		if n := count(f.taken(), "claim"); n != 2 {
			t.Fatalf("%d claims after the first wait, want 2", n)
		}
	})
}

func TestAShutdownAndAPauseAtOnceShareNoUnguardedState(t *testing.T) {
	// For the race detector: the job is looked at when the shutdown ended its context, while the pause marks it.
	for range 50 {
		ctx, shutDown := context.WithCancel(t.Context())
		server := &pauseTestServer{}
		pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, server)
		pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
		worker := NewLocalGateWorker(server, &heldRunner{})
		worker.Pause = pauser
		call, _ := pauser.beginClaim(ctx)
		job := call.end(true, false)
		done := make(chan struct{})
		go func() {
			defer close(done)
			shutDown()
			pauser.decide(t.Context(), machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonBattery})
		}()
		<-ctx.Done()
		err := worker.process(ctx, job, LocalGateJob{ID: "a"}, "lease")
		<-done
		job.end()
		if !errors.Is(err, context.Canceled) && !errors.Is(err, errJobReturned) {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestAJobStoppedBetweenCommandsSaysSo(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		f.work()
		f.pause(machine.ReasonBattery)
		f.wantLog("job a stopped (battery): it was running no command")
	})
}
