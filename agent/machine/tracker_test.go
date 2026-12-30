// Tests the tracker with a fake source and the fake clock of testing/synctest, so no test waits for real time.
package machine

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type fakeSource struct {
	in     chan Signals
	fail   chan error
	starts int
}

func newFakeSource() *fakeSource {
	return &fakeSource{in: make(chan Signals), fail: make(chan error)}
}

func (f *fakeSource) Run(ctx context.Context, deliver func(Signals)) error {
	f.starts++
	for {
		select {
		case <-ctx.Done():
			return nil
		case s := <-f.in:
			deliver(s)
		case err := <-f.fail:
			return err
		}
	}
}

var (
	atHome   = reading(LidOpen, PowerAC, 90, DisplayNo, ThermalNominal)
	inTheBag = reading(LidClosed, PowerBattery, 90, DisplayNo, ThermalNominal)
	atDesk   = reading(LidClosed, PowerAC, 90, DisplayYes, ThermalNominal)
)

// trackerFixture is a running tracker; it lives inside a synctest bubble.
type trackerFixture struct {
	*Tracker
	source  *fakeSource
	logged  bytes.Buffer
	updates int
	// asleep is how long the Mac has slept so far.
	asleep time.Duration
}

func startTracker(t *testing.T, settings Settings) *trackerFixture {
	t.Helper()
	f := &trackerFixture{source: newFakeSource()}
	previous := log.Writer()
	log.SetOutput(&f.logged)
	f.Tracker = NewTracker(f.source, settings)
	begin := time.Now()
	f.clock = func() Moment {
		awake := time.Hour + time.Since(begin)
		return Moment{Continuous: awake + f.asleep, Awake: awake}
	}
	f.OnUpdate = func(State) { f.updates++ }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		log.SetOutput(previous)
	})
	return f
}

func (f *trackerFixture) deliver(s Signals) { f.deliverRead(s, f.clock()) }

func (f *trackerFixture) deliverRead(s Signals, at Moment) {
	s.At = at
	f.source.in <- s
	synctest.Wait()
}

func (f *trackerFixture) want(t *testing.T, mode Mode, reason Reason, detail string) {
	t.Helper()
	state, _ := f.Watch()
	if d := state.Decision; d.Mode != mode || d.Reason != reason || !strings.Contains(d.Detail, detail) {
		t.Fatalf("decision = %+v, want %s %q with %q", d, mode, reason, detail)
	}
	if may, why := f.MayClaim(context.Background()); may != (mode == ModeWork) || may != (why == "") {
		t.Fatalf("may claim = %v (%q) in mode %s", may, why, mode)
	}
}

func (f *trackerFixture) wantLog(t *testing.T, parts ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(f.logged.String()), "\n")
	if len(lines) != len(parts) {
		t.Fatalf("logged %d lines, want %d:\n%s", len(lines), len(parts), f.logged.String())
	}
	for i, part := range parts {
		if !strings.Contains(lines[i], part) {
			t.Errorf("line %d = %q, want it to contain %q", i, lines[i], part)
		}
	}
}

func isClosed(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}

func TestNothingMayBeClaimedBeforeTheFirstReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		synctest.Wait()
		f.want(t, ModePaused, ReasonLidClosed, "not been read yet")
		if f.logged.Len() != 0 {
			t.Fatalf("logged %q before anything was read", f.logged.String())
		}
	})
}

func TestEachChangeIsToldAndLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		f.want(t, ModeWork, ReasonNone, "")
		opened, changed := f.Watch()
		for range 3 {
			time.Sleep(time.Second)
			f.deliver(atHome)
		}
		if isClosed(changed) || f.updates != 1 {
			t.Fatalf("identical readings: told %v, %d updates; want none and 1", isClosed(changed), f.updates)
		}
		charge := atHome
		charge.BatteryPercent = 89
		f.deliver(charge)
		if isClosed(changed) || f.updates != 2 {
			t.Fatalf("another charge: told %v, %d updates; want not told, 2", isClosed(changed), f.updates)
		}
		f.deliver(inTheBag)
		closed, next := f.Watch()
		if !isClosed(changed) || isClosed(next) || !closed.Since.After(opened.Since) {
			t.Fatalf("told %v, next one already closed %v, since %v after %v", isClosed(changed), isClosed(next), closed.Since, opened.Since)
		}
		f.want(t, ModePaused, ReasonLidClosed, "on battery")
		f.wantLog(t, "may work", "paused (lid-closed): the lid is closed")
	})
}

func TestAChangeOfKeepAwakeAloneIsTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		before, changed := f.Watch()
		f.deliver(atDesk)
		after, _ := f.Watch()
		if !isClosed(changed) || !before.Decision.MayKeepAwake || after.Decision.MayKeepAwake || !after.Since.Equal(before.Since) {
			t.Fatalf("told %v, before %+v, after %+v", isClosed(changed), before, after)
		}
		f.wantLog(t, "may work")
	})
}

func TestTheBatteryPauseIsRememberedBetweenReadings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 40})
		for i, s := range batteryRun(41, 40, 41, 42) {
			f.deliver(s)
			f.want(t, []Mode{ModeWork, ModePaused, ModePaused, ModeWork}[i], []Reason{ReasonNone, ReasonBattery, ReasonBattery, ReasonNone}[i], "")
		}
	})
}

func TestASilentSourceBecomesUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		time.Sleep(staleAfter - time.Second)
		f.want(t, ModeWork, ReasonNone, "")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		f.want(t, ModePaused, ReasonLidClosed, "no reading of the signals for 1m30s")
		if state, _ := f.Watch(); state.Signals.Lid != LidUnknown || state.Signals.Power != PowerUnknown {
			t.Fatalf("signals = %+v, want unknown", state.Signals)
		}
		time.Sleep(time.Hour)
		f.deliver(atHome)
		f.want(t, ModeWork, ReasonNone, "")
		f.wantLog(t, "may work", "no reading", "may work")
	})
}

func TestASourceThatNeverDeliversIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		time.Sleep(staleAfter + time.Second)
		synctest.Wait()
		f.want(t, ModePaused, ReasonLidClosed, "no reading")
		f.wantLog(t, "no reading")
	})
}

func TestAFailedSourceIsUnknownAndStartedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		for range 3 {
			f.source.fail <- errors.New("refused")
			synctest.Wait()
			f.want(t, ModePaused, ReasonLidClosed, "refused")
			time.Sleep(restartEvery + time.Second)
		}
		f.source.fail <- nil
		synctest.Wait()
		f.want(t, ModePaused, ReasonLidClosed, "the source ended")
		time.Sleep(restartEvery + time.Second)
		f.deliver(atHome)
		f.want(t, ModeWork, ReasonNone, "")
		if f.source.starts != 5 {
			t.Fatalf("started %d times, want 5", f.source.starts)
		}
		f.wantLog(t, "may work", "refused", "the source ended", "may work")
	})
}

func TestTheEndOfAProblemIsLoggedAlsoWithoutAChangeOfMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(inTheBag)
		f.source.fail <- errors.New("refused")
		time.Sleep(restartEvery + time.Second)
		f.deliver(inTheBag)
		f.deliver(inTheBag)
		f.wantLog(t, "the lid is closed, on battery", "refused", "the lid is closed, on battery")
	})
}

func TestAStoppingAgentMayNotClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if may, _ := f.MayClaim(ctx); may {
			t.Fatal("a stopping agent may claim")
		}
	})
}

// hangingSource never comes back, like a system call that hangs.
type hangingSource struct{ release chan struct{} }

func (h hangingSource) Run(context.Context, func(Signals)) error {
	<-h.release
	return nil
}

func TestAHangingSourceDoesNotHoldTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := hangingSource{release: make(chan struct{})}
		defer close(source.release)
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			NewTracker(source, Settings{BatteryMinPercent: 30}).Run(ctx)
		}()
		cancel()
		synctest.Wait()
		if !isClosed(stopped) {
			t.Fatal("Run waits for the hanging source")
		}
	})
}

func TestReadersMayWatchWhileTheStateChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		ctx, cancel := context.WithCancel(t.Context())
		var readers sync.WaitGroup
		seen := make([]int, 4)
		for i := range seen {
			readers.Go(func() {
				for {
					state, changed := f.Watch()
					if state.Decision.Mode == ModeWork && state.Signals.Lid != LidOpen {
						t.Errorf("torn state %+v", state)
					}
					f.MayClaim(ctx)
					select {
					case <-changed:
						seen[i]++
					case <-ctx.Done():
						return
					}
				}
			})
		}
		synctest.Wait()
		for range 50 {
			f.deliver(atHome)
			f.deliver(inTheBag)
		}
		cancel()
		readers.Wait()
		for i, n := range seen {
			if n != 100 {
				t.Errorf("reader %d saw %d changes, want 100", i, n)
			}
		}
	})
}
