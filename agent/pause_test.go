// Tests what the job loops do and tell the server when the Mac pauses, holds and may work again.
package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

func TestAClosedLidStopsBothJobsGivesThemBackAndIsSilent(t *testing.T) {
	pauseTest(t, []string{"a", "b"}, true, func(f *pauseFixture) {
		f.pass(time.Hour)
		f.want() // nothing is decided yet
		f.work()
		if calls := f.taken(); count(calls, "claim") != 2 || count(calls, "ready") != 1 || len(f.runner.jobs()) != 2 {
			t.Fatalf("calls %q, started %v", calls, f.runner.jobs())
		}
		f.pass(time.Minute)
		f.taken()
		f.pause(machine.ReasonLidClosed)
		f.want("release a lid-closed", "release b lid-closed", "paused lid-closed")
		if f.runner.count() != 2 || !f.pauser.Quiet() {
			t.Fatalf("stopped %d, quiet %v", f.runner.count(), f.pauser.Quiet())
		}
		f.pass(12 * time.Hour)
		f.want()
		f.wantLog("stopped (lid-closed)", "stopped (lid-closed)", "lid closed: 2 job(s) given back, server told: yes")

		f.with(func(s *pauseTestServer) { s.jobs = []string{"a"} })
		f.work()
		f.pass(localGateIdleWait)
		if calls := f.taken(); calls[0] != "ready" && calls[0] != "claim" && calls[0] != "claim-release" || count(calls, "ready") != 1 || count(calls, "claim") == 0 || count(calls, "claim-release") == 0 {
			t.Fatalf("calls after the lid opened: %q", calls)
		}
		close(f.runner.finish)
		f.pass(time.Second)
		if calls := f.taken(); count(calls, "complete a passed") != 1 {
			t.Fatalf("the job was not finished: %q", calls)
		}
	})
}

func TestABatteryOrHeatPauseIsReportedUntilTheServerKnows(t *testing.T) {
	for _, reason := range []machine.Reason{machine.ReasonBattery, machine.ReasonHeat} {
		t.Run(string(reason), func(t *testing.T) {
			pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
				f.work()
				f.taken()
				f.with(failAll)
				f.pause(reason)
				f.want("release a "+string(reason), "paused "+string(reason))
				if f.pauser.Quiet() {
					t.Fatal("only a closed lid is silent")
				}
				f.pass(2 * time.Second)
				f.want("paused " + string(reason))
				f.with(func(s *pauseTestServer) { clear(s.fail) })
				f.pass(4 * time.Second)
				f.want("paused " + string(reason))
				f.pass(time.Hour)
				f.want()
				f.wantLog("stopped ("+string(reason)+")", "not told", "job a was not given back")
			})
		})
	}
}

func TestAHoldLetsTheRunningJobFinishAndClaimsNothing(t *testing.T) {
	pauseTest(t, []string{"a"}, true, func(f *pauseFixture) {
		f.work()
		f.taken()
		f.set(machine.ModeHold, machine.ReasonHeat)
		f.want("paused heat")
		f.pass(time.Minute)
		f.want("heartbeat a", "heartbeat a", "heartbeat a")
		close(f.runner.finish)
		f.pass(time.Hour)
		f.want("complete a passed")
		if f.runner.count() != 0 {
			t.Fatal("a hold stopped the job")
		}
		// The server knows the reason already.
		f.pause(machine.ReasonHeat)
		f.want()
		f.work()
		f.pass(localGateIdleWait)
		if calls := f.taken(); count(calls, "claim") < 2 || count(calls, "claim-release") != 1 || count(calls, "ready") != 1 {
			t.Fatalf("calls after the hold: %q", calls)
		}
	})
}

func TestAHoldThatTurnsIntoAPauseStopsTheJob(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		f.work()
		f.set(machine.ModeHold, machine.ReasonHeat)
		f.taken()
		f.pause(machine.ReasonHeat)
		f.want("release a heat")
	})
}

func TestAClosedLidWithEveryCallFailingLogsTheSummaryOnly(t *testing.T) {
	pauseTest(t, []string{"a"}, true, func(f *pauseFixture) {
		f.work()
		f.taken()
		f.with(failAll)
		f.pause(machine.ReasonLidClosed)
		f.want("release a lid-closed", "paused lid-closed")
		f.pass(24 * time.Hour)
		f.want()
		f.wantLog("job a stopped (lid-closed)", "lid closed: 0 job(s) given back, server told: no")
	})
}

func TestTheStateIsToldWhileTheJobIsStillBeingStopped(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		f.work()
		f.taken()
		release := make(chan struct{})
		f.with(func(s *pauseTestServer) { s.hold["release"] = release })
		f.pause(machine.ReasonLidClosed)
		f.want("release a lid-closed", "paused lid-closed")
		f.wantLog("job a stopped")
		close(release)
		f.pass(0)
		f.wantLog("1 job(s) given back, server told: yes")
	})
}

// claimsHeld starts a fixture whose two claims wait for the returned channel.
func claimsHeld(f *pauseFixture) chan struct{} {
	hold := make(chan struct{})
	f.with(func(s *pauseTestServer) { s.hold["claim"] = hold })
	f.work()
	f.taken()
	return hold
}

func TestAClaimInFlightEndsBeforeThePauseIsReported(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		hold := claimsHeld(f)
		f.pause(machine.ReasonLidClosed)
		f.want()
		f.pass(claimEndWait / 2)
		close(hold)
		f.pass(0)
		f.want("release a lid-closed", "paused lid-closed")
		f.pass(time.Hour)
		f.want()
		if len(f.runner.jobs()) != 0 {
			t.Fatal("a job was started on a paused Mac")
		}
		f.wantLog("job a came when the Mac had paused (lid-closed)", "1 job(s) given back, server told: yes")
	})
}

func TestAClaimThatEndsAfterTheReportIsFollowedByAnother(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		hold := claimsHeld(f)
		f.pause(machine.ReasonLidClosed)
		f.pass(claimEndWait)
		f.want("paused lid-closed")
		f.pass(time.Second)
		close(hold)
		f.pass(0)
		f.want("release a lid-closed", "paused lid-closed")
		f.pass(time.Hour)
		f.want()
	})
}

func TestAClaimThatHangsIsGivenUpDuringAPause(t *testing.T) {
	pauseTest(t, nil, false, func(f *pauseFixture) {
		claimsHeld(f)
		f.pause(machine.ReasonLidClosed)
		f.pass(time.Hour)
		f.want("paused lid-closed", "paused lid-closed")
		f.wantLog("0 job(s) given back, server told: yes")
	})
}

func TestAJobThatArrivesInAHoldIsNotStarted(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		hold := claimsHeld(f)
		f.set(machine.ModeHold, machine.ReasonHeat)
		close(hold)
		f.pass(0)
		f.want("release a heat", "paused heat")
		if len(f.runner.jobs()) != 0 {
			t.Fatal("a job was started in a hold")
		}
	})
}

func TestAReadyReportInFlightIsFollowedByThePause(t *testing.T) {
	pauseTest(t, nil, false, func(f *pauseFixture) {
		hold := make(chan struct{})
		f.with(func(s *pauseTestServer) { s.hold["ready"] = hold })
		f.work()
		f.taken()
		f.pause(machine.ReasonBattery)
		f.pass(claimEndWait)
		f.want("paused battery")
		close(hold)
		f.pass(time.Hour)
		f.want("paused battery")
	})
}

func TestACancelAndAPauseEndTheJobOnce(t *testing.T) {
	for name, pauseFirst := range map[string]bool{"pause first": true, "cancel first": false} {
		t.Run(name, func(t *testing.T) {
			pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
				f.work()
				f.taken()
				answer := make(chan struct{})
				f.with(func(s *pauseTestServer) { s.hold["heartbeat"], s.cancel = answer, true })
				f.pass(localGateHeartbeatEvery)
				f.with(func(s *pauseTestServer) { s.calls = nil })
				if pauseFirst {
					f.machine.set(machine.ModePaused, machine.ReasonBattery)
					close(answer)
				} else {
					close(answer)
					f.pass(0)
					f.machine.set(machine.ModePaused, machine.ReasonBattery)
				}
				f.pass(time.Hour)
				calls := f.taken()
				if ends := count(calls, "release a battery") + count(calls, "complete a cancelled"); ends != 1 || count(calls, "complete a failed") != 0 {
					t.Fatalf("the job ended %d times: %q", ends, calls)
				}
				if !pauseFirst && count(calls, "complete a cancelled") != 1 {
					t.Fatalf("the server's cancel was lost: %q", calls)
				}
			})
		})
	}
}

func TestAFlappingStateLeavesNothingRunning(t *testing.T) {
	pauseTest(t, []string{"a", "b", "c", "d"}, false, func(f *pauseFixture) {
		f.pause(machine.ReasonBattery)
		for range 3 {
			f.machine.set(machine.ModeWork, machine.ReasonNone)
			f.pass(300 * time.Millisecond)
			f.machine.set(machine.ModePaused, machine.ReasonBattery)
			f.pass(300 * time.Millisecond)
		}
		f.pass(time.Minute)
		calls := f.taken()
		if len(f.runner.jobs()) == 0 || f.runner.count() != len(f.runner.jobs()) {
			t.Fatalf("started %v, stopped %d", f.runner.jobs(), f.runner.count())
		}
		if last := slices.MaxFunc([]string{"ready", "claim", "paused battery"}, func(a, b string) int {
			return lastIndex(calls, a) - lastIndex(calls, b)
		}); last != "paused battery" {
			t.Fatalf("the last word to the server was %q: %q", last, calls)
		}
	})
}

func lastIndex(calls []string, call string) int {
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i] == call {
			return i
		}
	}
	return -1
}

func TestWorkAfterAPauseEndsTheWaitAfterErrors(t *testing.T) {
	pauseTest(t, nil, true, func(f *pauseFixture) {
		f.with(failAll)
		f.work()
		f.pass(5 * time.Minute)
		f.pause(machine.ReasonBattery)
		f.with(func(s *pauseTestServer) { clear(s.fail) })
		f.pass(time.Second)
		f.taken()
		f.work()
		if calls := f.taken(); count(calls, "claim") != 2 || count(calls, "claim-release") != 1 {
			t.Fatalf("claims at once after the pause: %q", calls)
		}
	})
}

func TestAStoppingAgentStillGivesAPausedJobBack(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		f.work()
		f.taken()
		hold := make(chan struct{})
		f.with(func(s *pauseTestServer) { s.hold["release"] = hold })
		f.pause(machine.ReasonBattery)
		f.stop()
		f.pass(time.Second)
		close(hold)
		f.pass(0)
		f.wantLog("job a stopped (battery)")
		f.pauser.mu.Lock()
		defer f.pauser.mu.Unlock()
		if f.pauser.returned != 1 {
			t.Fatal("the job was not given back")
		}
	})
}

func TestAShutdownIsNoPause(t *testing.T) {
	pauseTest(t, []string{"a"}, false, func(f *pauseFixture) {
		f.work()
		f.taken()
		f.stop()
		f.pass(time.Minute)
		f.want()
	})
}

const stoppedByBattery = "failed CI Scope: STOPPED — the Mac paused (battery) during the release build; push the tag again to retry"

func TestAPauseStopsAReleaseBuildAndSaysSo(t *testing.T) {
	pauseTest(t, nil, true, func(f *pauseFixture) {
		building := false
		f.with(func(s *pauseTestServer) { s.releases = []string{"r"} })
		f.releases.run = func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
			building = true
			<-ctx.Done()
			return nil, ctx.Err()
		}
		f.work()
		f.taken()
		if !building {
			t.Fatal("no release was building")
		}
		f.pause(machine.ReasonBattery)
		f.want("complete-release r "+stoppedByBattery, "paused battery")
		f.pass(time.Hour)
		f.want()
	})
}

func TestAStoppedReleaseIsReportedLaterWhenTheServerCannotBeReached(t *testing.T) {
	pauseTest(t, nil, true, func(f *pauseFixture) {
		f.with(func(s *pauseTestServer) { s.releases = []string{"r"} })
		f.releases.run = func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		f.work()
		f.with(failAll)
		f.pause(machine.ReasonLidClosed)
		f.pass(time.Hour)
		f.taken()
		f.with(func(s *pauseTestServer) { clear(s.fail) })
		f.logged.Reset()
		f.work()
		f.pass(time.Hour)
		reports := 0
		for _, call := range f.taken() {
			if strings.HasPrefix(call, "complete-release r failed CI Scope: STOPPED — the Mac paused (lid-closed)") {
				reports++
			}
		}
		if reports != 1 {
			t.Fatalf("reported %d times, want once", reports)
		}
	})
}

func TestAReleaseThatArrivesDuringAPauseIsNotBuilt(t *testing.T) {
	pauseTest(t, nil, true, func(f *pauseFixture) {
		hold := make(chan struct{})
		f.with(func(s *pauseTestServer) { s.releases, s.hold["claim-release"] = []string{"r"}, hold })
		f.releases.run = func(context.Context, string, string, ...string) ([]byte, error) {
			t.Error("a command ran on a paused Mac")
			return nil, nil
		}
		f.work()
		f.taken()
		f.pause(machine.ReasonBattery)
		close(hold)
		f.pass(0)
		f.want("complete-release r "+stoppedByBattery, "paused battery")
	})
}

func TestALoopSleepsThroughAPauseInsteadOfAsking(t *testing.T) {
	pauseTest(t, nil, false, func(f *pauseFixture) {
		f.pause(machine.ReasonBattery)
		asked := 0
		worker := NewLocalGateWorker(f.server, f.runner)
		worker.Pause = f.pauser
		worker.MayClaim = func(context.Context) (bool, string) { asked++; return false, "" }
		ctx, cancel := context.WithCancel(f.Context())
		done := make(chan struct{})
		go func() { defer close(done); worker.Loop(ctx) }()
		f.pass(time.Hour)
		cancel()
		<-done
		if asked != 0 {
			t.Fatalf("the loop woke %d times during the pause", asked)
		}
	})
}

func TestNoClaimBeginsUnlessTheMacMayWork(t *testing.T) {
	for _, mode := range []machine.Mode{machine.ModeHold, machine.ModePaused, machine.ModeWork} {
		p := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
		if _, ok := p.beginClaim(t.Context()); ok {
			t.Fatal("a claim began before the first decision")
		}
		p.decide(t.Context(), machine.Decision{Mode: mode, Reason: machine.ReasonHeat})
		if _, ok := p.beginClaim(t.Context()); ok != (mode == machine.ModeWork) {
			t.Errorf("a claim began in mode %s: %v", mode, ok)
		}
	}
}
