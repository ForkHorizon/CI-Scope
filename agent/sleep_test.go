// Tests in fake time when the Mac is held awake, and what happens between a sleep notice and the answer to it.
package agent

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// fakeMac records the hold and lets the test send the notices of a sleep.
type fakeMac struct {
	mu            sync.Mutex
	held          bool
	fail          error
	takes, breaks int
	misused       bool
	notices       error
	asked         int
	sleep         func(context.Context)
	woke          func()
}

func (m *fakeMac) NewHold() machine.Hold { return m }
func (m *fakeMac) Wake() machine.Wake    { return machine.WakeFull }

func (m *fakeMac) change(to bool, count *int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.misused = m.misused || m.held == to
	m.held = to
	*count++
	return nil
}

func (m *fakeMac) Take() error    { return m.change(true, &m.takes) }
func (m *fakeMac) Release() error { return m.change(false, &m.breaks) }

func (m *fakeMac) FollowSleep(ctx context.Context, sleep func(context.Context), woke func()) error {
	m.mu.Lock()
	m.asked++
	m.sleep, m.woke = sleep, woke
	err := m.notices
	m.mu.Unlock()
	if err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (m *fakeMac) set(change func(*fakeMac)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(m)
}

// sleepFixture is a pauseFixture on a Mac; it is also what machine.Tracker is to the Pauser.
type sleepFixture struct {
	*pauseFixture
	mac  *fakeMac
	mu   sync.Mutex
	told []bool
}

func (f *sleepFixture) state(decision machine.Decision) {
	f.machine.mu.Lock()
	defer f.machine.mu.Unlock()
	f.machine.state = machine.State{Decided: true, Decision: decision}
	close(f.machine.changed)
	f.machine.changed = make(chan struct{})
}

func (f *sleepFixture) WillSleep() {
	if state, _ := f.machine.Watch(); state.Decision.Mode != machine.ModePaused {
		f.state(machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonSleep})
	}
}

func (f *sleepFixture) Woke() { f.state(onLap) }

func (f *sleepFixture) SetKeepAwake(held bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, held)
}

var (
	onLap = machine.Decision{Mode: machine.ModeWork, MayKeepAwake: true}
	desk  = machine.Decision{Mode: machine.ModeWork}
)

func sleepTest(t *testing.T, jobs []string, mac *fakeMac, body func(f *sleepFixture)) {
	t.Helper()
	pauseTest(t, jobs, true, func(p *pauseFixture) {
		f := &sleepFixture{pauseFixture: p, mac: mac}
		ctx, cancel := context.WithCancel(p.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.pauser.FollowMac(ctx, f.mac, f) }()
		stop := p.stop
		p.stop = func() { stop(); cancel() }
		defer func() { p.stop(); <-done }()
		body(f)
	})
}

// wantHeld checks the hold, how often it was taken, and that the state file was told the same.
func (f *sleepFixture) wantHeld(held bool, takes int) {
	f.Helper()
	synctest.Wait()
	f.mac.mu.Lock()
	defer f.mac.mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mac.held != held || f.mac.takes != takes || f.mac.misused || len(f.told) != f.mac.takes+f.mac.breaks || len(f.told) > 0 && f.told[len(f.told)-1] != held {
		f.Fatalf("held %v, taken %d times, misused %v, told %v; want held %v, taken %d times", f.mac.held, f.mac.takes, f.mac.misused, f.told, held, takes)
	}
}

// sleep sends a sleep notice as the Mac does, and gives the time until it was answered.
func (f *sleepFixture) sleep() time.Duration {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(f.Context(), 4500*time.Millisecond)
	defer cancel()
	f.mac.sleep(ctx)
	return time.Since(begin)
}

func (f *sleepFixture) queue(jobs ...string) {
	f.with(func(s *pauseTestServer) { s.jobs = append(s.jobs, jobs...) })
}

// holdCalls makes the calls of this kind wait; each send on the channel lets the longest waiting one go on.
func (f *sleepFixture) holdCalls(kind string) chan struct{} {
	held := make(chan struct{})
	f.with(func(s *pauseTestServer) { s.hold[kind] = held })
	return held
}

func TestTheMacIsHeldAwakeWhileAJobRunsAndUntilTheNextClaimFindsNothing(t *testing.T) {
	sleepTest(t, nil, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.pass(time.Minute)
		f.wantHeld(false, 0)
		f.queue("a")
		f.pass(localGateIdleWait)
		f.wantHeld(true, 1)
		f.pass(time.Hour)
		f.wantHeld(true, 1)
		claims := f.holdCalls("claim")
		f.pass(localGateIdleWait) // the idle loop now has a claim open from before the end of the job
		f.runner.finish <- struct{}{}
		f.wantHeld(true, 1)
		claims <- struct{}{}
		f.wantHeld(true, 1)
		f.pass(time.Second)
		before := time.Now()
		claims <- struct{}{}
		f.wantHeld(false, 1)
		if !time.Now().Equal(before) {
			t.Fatal("the hold was not released at once")
		}
		close(claims)
		f.pass(time.Hour)
		f.wantHeld(false, 1)
	})
}

func TestAJobFoundRightAfterAnotherKeepsTheSameHold(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.wantHeld(true, 1)
		claims := f.holdCalls("claim")
		f.pass(localGateIdleWait)
		f.runner.finish <- struct{}{}
		f.wantHeld(true, 1)
		claims <- struct{}{}
		f.queue("b")
		f.pass(time.Second)
		f.wantHeld(true, 1)
		claims <- struct{}{}
		close(claims)
		f.pass(time.Minute)
		if !slices.Equal(f.runner.jobs(), []string{"a", "b"}) {
			t.Fatalf("runs %q", f.runner.jobs())
		}
		f.wantHeld(true, 1)
		f.runner.finish <- struct{}{}
		f.wantHeld(false, 1)
	})
}

func TestTheHoldDoesNotWaitLongForAClaimThatIsNotAnswered(t *testing.T) {
	for name, claims := range map[string]func(f *sleepFixture){
		"claims fail": func(f *sleepFixture) { f.with(func(s *pauseTestServer) { s.fail["claim"] = errOffline }) },
		"claims hang": func(f *sleepFixture) { f.holdCalls("claim"); f.holdCalls("claim-release") },
	} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
				f.state(onLap)
				f.pass(time.Second) // so that the release loop asks at another moment than the limit
				f.wantHeld(true, 1)
				claims(f)
				f.runner.finish <- struct{}{}
				f.pass(nextClaimWait - time.Millisecond)
				f.wantHeld(true, 1)
				f.pass(time.Millisecond)
				f.wantHeld(false, 1)
				if nextClaimWait > 15*time.Second {
					t.Errorf("the limit is %v", nextClaimWait)
				}
				f.pass(time.Hour)
				f.wantHeld(false, 1)
			})
		})
	}
}

func TestNothingButWorkKeepsTheHoldAfterAJob(t *testing.T) {
	for name, decision := range map[string]machine.Decision{
		"sleep":                {Mode: machine.ModePaused, Reason: machine.ReasonSleep},
		"a hold for heat":      {Mode: machine.ModeHold, Reason: machine.ReasonHeat, MayKeepAwake: true},
		"lid closed at a desk": desk,
	} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
				f.state(onLap)
				f.pass(time.Second)
				f.holdCalls("claim")
				f.runner.finish <- struct{}{}
				f.wantHeld(true, 1)
				f.state(decision)
				f.wantHeld(false, 1)
				// Nor does it come back without a job.
				f.state(onLap)
				f.wantHeld(false, 1)
			})
		})
	}
}

func TestAnEmptyClaimOfTheOtherQueueDoesNotEndTheHold(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.wantHeld(true, 1)
		f.pass(releaseIdleWait - time.Second)
		f.holdCalls("claim")
		f.runner.finish <- struct{}{}
		f.taken()
		f.pass(2 * time.Second)
		if calls := f.taken(); !slices.Contains(calls, "claim-release") {
			t.Fatalf("calls %q", calls)
		}
		f.wantHeld(true, 1)
	})
}

func TestTwoJobsShareOneHoldUntilBothEnd(t *testing.T) {
	sleepTest(t, []string{"a", "b"}, &fakeMac{}, func(f *sleepFixture) {
		complete := f.holdCalls("complete")
		f.state(onLap)
		f.wantHeld(true, 1)
		claims := f.holdCalls("claim")
		close(f.runner.finish)
		// Both runs ended; their reports still need the network.
		f.wantHeld(true, 1)
		complete <- struct{}{}
		f.wantHeld(true, 1)
		claims <- struct{}{} // an empty claim beside the job that is left
		f.wantHeld(true, 1)
		complete <- struct{}{}
		f.wantHeld(true, 1)
		claims <- struct{}{}
		f.wantHeld(false, 1)
	})
}

// slowRunner takes a while to stop, as real processes do.
type slowRunner struct{ stopped chan struct{} }

func (r slowRunner) Run(ctx context.Context, _ LocalGateJob) (LocalGateReport, error) {
	<-ctx.Done()
	<-r.stopped
	return LocalGateReport{}, ctx.Err()
}

func TestAJobThatIsBeingStoppedDoesNotHoldTheMacAfterThePause(t *testing.T) {
	sleepTest(t, nil, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		synctest.Wait()
		runner := slowRunner{make(chan struct{})}
		worker := NewLocalGateWorker(f.server, runner)
		worker.Pause = f.pauser
		f.holdCalls("claim-release")
		f.queue("a")
		ended := make(chan error, 1)
		go func() { _, err := worker.RunOnce(f.Context()); ended <- err }()
		f.wantHeld(true, 1)
		f.pause(machine.ReasonBattery)
		f.wantHeld(false, 1)
		f.state(onLap)
		f.pass(time.Second)
		f.wantHeld(false, 1)
		close(runner.stopped)
		if err := <-ended; !errors.Is(err, errJobReturned) {
			t.Error(err)
		}
		f.wantHeld(false, 1)
	})
}

func TestAReleaseBuildHoldsTheMacAwakeToo(t *testing.T) {
	sleepTest(t, nil, &fakeMac{}, func(f *sleepFixture) {
		building, built := make(chan struct{}), make(chan struct{})
		f.releases.run = func(context.Context, string, string, ...string) ([]byte, error) {
			close(building)
			<-built
			return nil, errors.New("no network in this test")
		}
		f.with(func(s *pauseTestServer) { s.releases = []string{"r"} })
		f.state(onLap)
		<-building
		f.wantHeld(true, 1)
		close(built)
		f.wantHeld(false, 1)
	})
}

func TestTheHoldIsReleasedWhenTheStateForbidsIt(t *testing.T) {
	for name, decision := range map[string]machine.Decision{
		"lid closed":           {Mode: machine.ModePaused, Reason: machine.ReasonLidClosed},
		"battery":              {Mode: machine.ModePaused, Reason: machine.ReasonBattery},
		"heat":                 {Mode: machine.ModePaused, Reason: machine.ReasonHeat},
		"lid closed at a desk": desk,
	} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
				f.state(onLap)
				f.wantHeld(true, 1)
				before := time.Now()
				f.state(decision)
				f.wantHeld(false, 1)
				if !time.Now().Equal(before) || decision.Mode == machine.ModeWork && f.runner.count() != 0 {
					t.Fatalf("released after %v, %d runs stopped", time.Since(before), f.runner.count())
				}
			})
		})
	}
}

func TestAJobAtADeskWithTheLidClosedTakesNoHold(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(desk)
		f.pass(time.Minute)
		if len(f.runner.jobs()) != 1 {
			t.Fatal("the job does not run")
		}
		f.wantHeld(false, 0)
		f.state(onLap)
		f.wantHeld(true, 1)
	})
}

func TestAHoldForHeatKeepsTheMacAwakeForTheRunningJob(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.wantHeld(true, 1)
		f.state(machine.Decision{Mode: machine.ModeHold, Reason: machine.ReasonHeat, MayKeepAwake: true})
		f.wantHeld(true, 1)
		close(f.runner.finish)
		f.wantHeld(false, 1)
	})
}

func TestAStoppingAgentReleasesTheHold(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.wantHeld(true, 1)
		f.stop()
		f.wantHeld(false, 1)
	})
}

func TestARefusedHoldIsTriedAgainAndLoggedOnce(t *testing.T) {
	refused := errors.New("macOS refused the hold")
	sleepTest(t, []string{"a"}, &fakeMac{fail: refused}, func(f *sleepFixture) {
		f.state(onLap)
		f.pass(time.Minute)
		f.wantHeld(false, 0)
		f.wantLog("macOS refused the hold")
		f.mac.set(func(m *fakeMac) { m.fail = nil })
		f.pass(holdRetryWait)
		f.wantHeld(true, 1)
		// A release that fails is repeated until it succeeds: nothing may keep the Mac awake for good.
		f.mac.set(func(m *fakeMac) { m.fail = refused })
		close(f.runner.finish)
		f.pass(time.Minute)
		f.wantHeld(true, 1)
		f.mac.set(func(m *fakeMac) { m.fail = nil })
		f.pass(holdRetryWait)
		f.wantHeld(false, 1)
	})
}

func TestBeforeASleepTheJobsAreStoppedAndGivenBack(t *testing.T) {
	for _, jobs := range [][]string{nil, {"a"}, {"a", "b"}} {
		sleepTest(t, jobs, &fakeMac{}, func(f *sleepFixture) {
			f.state(onLap)
			f.pass(localGateIdleWait / 2)
			f.taken()
			f.logged.Reset()
			if took := f.sleep(); took != 0 {
				t.Errorf("%d jobs: the sleep waited %v", len(jobs), took)
			}
			// Read without waiting: all of this must have happened before the Mac was let go.
			calls := []string{"paused sleep"}
			for _, job := range jobs {
				calls = append(calls, "release "+job+" sleep")
			}
			f.want(calls...)
			if f.runner.count() != len(jobs) {
				t.Errorf("%d of %d runs stopped", f.runner.count(), len(jobs))
			}
			f.wantHeld(false, min(1, len(jobs)))
			f.pass(time.Hour)
			f.want()
			f.with(func(s *pauseTestServer) { s.jobs = []string{"later"} })
			f.mac.woke()
			f.pass(time.Second)
			if calls := f.taken(); !slices.Contains(calls, "ready") || !slices.Contains(f.runner.jobs(), "later") {
				t.Errorf("after the wake: calls %q, runs %q", calls, f.runner.jobs())
			}
		})
	}
}

func TestTheSleepWaitsForASlowServerOnlyWithinItsLimit(t *testing.T) {
	for name, kind := range map[string]string{"release": "release", "state": "paused", "claim": "claim", "claim, and no state is taken": "claim"} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
				f.state(onLap)
				f.pass(time.Second)
				f.with(func(s *pauseTestServer) { s.hold[kind] = make(chan struct{}) })
				if name != kind && kind == "claim" {
					f.with(func(s *pauseTestServer) { s.fail["paused"] = errOffline })
				}
				f.pass(localGateIdleWait) // the idle loop has a claim open by now
				if took := f.sleep(); took != 4500*time.Millisecond {
					t.Errorf("the sleep waited %v, want 4.5s", took)
				}
			})
		})
	}
}

func TestAServerThatIsDownDoesNotDelayTheSleep(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.pass(time.Second)
		f.with(failAll)
		if took := f.sleep(); took != 0 || f.runner.count() != 1 {
			t.Errorf("the sleep waited %v, %d runs stopped", took, f.runner.count())
		}
	})
}

func TestASecondSleepNoticeAndOneDuringAPauseAreAnsweredAtOnce(t *testing.T) {
	sleepTest(t, []string{"a"}, &fakeMac{}, func(f *sleepFixture) {
		f.state(onLap)
		f.pass(time.Second)
		f.sleep()
		f.taken()
		if took := f.sleep(); took != 0 {
			t.Errorf("the second notice waited %v", took)
		}
		f.want()
		f.state(machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonLidClosed})
		if took := f.sleep(); took != 0 {
			t.Errorf("the notice with the lid closed waited %v", took)
		}
		f.want("paused lid-closed")
	})
}

func TestRefusedSleepNoticesAreAskedForAgain(t *testing.T) {
	sleepTest(t, nil, &fakeMac{notices: errors.New("no notices")}, func(f *sleepFixture) {
		f.pass(3*sleepNoticesRetryWait + time.Second)
		f.wantLog("the Mac's sleep is not noticed in advance")
		if f.mac.asked != 4 {
			t.Errorf("asked %d times, want 4", f.mac.asked)
		}
	})
}

func TestASleepNoticeBeforeTheFirstReadingIsAnsweredAtOnce(t *testing.T) {
	sleepTest(t, nil, &fakeMac{}, func(f *sleepFixture) {
		synctest.Wait()
		ctx, cancel := context.WithTimeout(f.Context(), time.Minute)
		defer cancel()
		begin := time.Now()
		// The stand-in before the first reading: paused, with a reason nobody decided.
		f.machine.mu.Lock()
		f.machine.state.Decision = machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonLidClosed}
		f.machine.mu.Unlock()
		f.mac.sleep(ctx)
		if took := time.Since(begin); took != 0 {
			t.Errorf("the sleep waited %v", took)
		}
	})
}
