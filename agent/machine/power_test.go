// Tests the answers to the power messages and what the tracker decides between a sleep notice and a full wake.
package machine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheQuestionWhetherTheMacCanSleepIsAlwaysAllowedAtOnce(t *testing.T) {
	allowed := 0
	fail := func(context.Context) { t.Error("the question was taken for a sleep") }
	answer(t.Context(), powerCanSleep, func() { allowed++ }, fail, func() { t.Error("the question was taken for a wake") })
	if allowed != 1 {
		t.Fatalf("allowed %d times, want once", allowed)
	}
	source, err := os.ReadFile("power_darwin.c")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "IOCancelPowerChange") {
		t.Error("the C side can veto a sleep")
	}
	if types := regexp.MustCompile(`kIOPMAssert(ion)?(Type)?(Prevent|No)\w+`).FindAllString(string(source), -1); len(types) != 1 || types[0] != "kIOPMAssertPreventUserIdleSystemSleep" {
		t.Errorf("assertion types %q, want only the one against idle sleep", types)
	}
}

func TestASleepIsAllowedWhenTheJobsAreGoneOrAfterItsLimit(t *testing.T) {
	for name, row := range map[string]struct{ takes, want time.Duration }{
		"at once":      {0, 0},
		"in time":      {2 * time.Second, 2 * time.Second},
		"far too slow": {time.Hour, sleepAnswerLimit},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				begin := time.Now()
				allowed := time.Duration(-1)
				answer(t.Context(), powerWillSleep, func() { allowed = time.Since(begin) },
					func(context.Context) { time.Sleep(row.takes) }, func() { t.Error("woke") })
				if allowed != row.want || allowed > 5*time.Second {
					t.Fatalf("allowed after %v, want %v", allowed, row.want)
				}
				time.Sleep(row.takes)
			})
		})
	}
}

func TestOnlyAWakeMessageIsAWake(t *testing.T) {
	woke := 0
	for _, message := range []int{0, powerWoke, 99} {
		answer(t.Context(), message, func() { t.Error("allowed") }, func(context.Context) { t.Error("slept") }, func() { woke++ })
	}
	if woke != 1 {
		t.Fatalf("woke %d times, want 1", woke)
	}
}

func TestTheWakeIsReadFromTheCapabilities(t *testing.T) {
	// 15 was read on an awake Mac, with the display on and also with only the display asleep; pmset lists CDNP (processor, disk, network, push) for its background wakes.
	for capabilities, want := range map[int]Wake{-1: WakeUnknown, 0: WakeUnknown, 1: WakeDark, 9: WakeDark, 3: WakeFull, 15: WakeFull} {
		if got := wakeOf(capabilities); got != want {
			t.Errorf("%d: got %s, want %s", capabilities, got, want)
		}
	}
}

// fakeMac is a fakeSource on a Mac whose wake state the test sets.
type fakeMac struct {
	*fakeSource
	now atomic.Value
}

func (m *fakeMac) FollowSleep(context.Context, func(context.Context), func()) error { return nil }
func (m *fakeMac) NewHold() Hold                                                    { return nil }
func (m *fakeMac) Wake() Wake {
	wake, _ := m.now.Load().(Wake)
	return wake
}

type sleepFixture struct {
	*trackerFixture
	mac *fakeMac
}

func sleepTest(t *testing.T, body func(t *testing.T, f sleepFixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f := sleepFixture{trackerFixture: startTracker(t, Settings{BatteryMinPercent: 30})}
		f.mac = &fakeMac{fakeSource: f.source}
		f.Tracker.mac = f.mac
		f.mac.now.Store(WakeFull)
		body(t, f)
	})
}

func TestAnAnnouncedSleepPausesUntilAReadingAfterTheWake(t *testing.T) {
	sleepTest(t, func(t *testing.T, f sleepFixture) {
		f.deliver(atHome)
		_, changed := f.Watch()
		f.WillSleep()
		f.want(t, ModePaused, ReasonSleep, "goes to sleep")
		if state, _ := f.Watch(); !isClosed(changed) || state.Decision.MayKeepAwake {
			t.Fatalf("told %v, state %+v", isClosed(changed), state)
		}
		// A reading on the way down changes nothing, nor does one in a background wake.
		time.Sleep(time.Second)
		f.deliver(atHome)
		f.want(t, ModePaused, ReasonSleep, "")
		f.asleep += time.Hour
		f.mac.now.Store(WakeDark)
		f.deliver(atHome)
		f.want(t, ModePaused, ReasonSleep, "background wake")
		// Even when the Mac says it woke.
		f.Woke()
		f.deliver(atHome)
		f.want(t, ModePaused, ReasonSleep, "background wake")
		f.WillSleep()
		f.asleep += time.Hour
		f.mac.now.Store(WakeUnknown)
		before := f.clock()
		time.Sleep(time.Millisecond)
		f.Woke()
		f.want(t, ModePaused, ReasonSleep, "")
		f.deliverRead(atHome, before)
		f.want(t, ModePaused, ReasonSleep, "")
		f.deliver(atHome)
		f.want(t, ModeWork, ReasonNone, "")
	})
}

func TestALostWakeNoticeDoesNotStopTheAgentForGood(t *testing.T) {
	for name, pass := range map[string]func(f sleepFixture){
		"after a sleep":                     func(f sleepFixture) { f.asleep += time.Minute },
		"after a sleep that did not happen": func(sleepFixture) { time.Sleep(wakeNoticeWait + time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, func(t *testing.T, f sleepFixture) {
				f.deliver(atHome)
				f.WillSleep()
				pass(f)
				f.deliver(atHome)
				f.want(t, ModeWork, ReasonNone, "")
			})
		})
	}
}

func TestAPauseInForceKeepsItsReasonThroughTheSleepNotice(t *testing.T) {
	low := reading(LidOpen, PowerBattery, 20, DisplayNo, ThermalNominal)
	hot := reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious)
	for name, row := range map[string]struct {
		signals Signals
		want    Reason
	}{"lid": {inTheBag, ReasonLidClosed}, "battery": {low, ReasonBattery}, "a hold for heat becomes a pause": {hot, ReasonSleep}} {
		t.Run(name, func(t *testing.T) {
			sleepTest(t, func(t *testing.T, f sleepFixture) {
				f.deliver(row.signals)
				f.WillSleep()
				f.want(t, ModePaused, row.want, "")
				f.deliver(atHome)
				f.want(t, ModePaused, ReasonSleep, "")
				f.deliver(inTheBag)
				f.want(t, ModePaused, ReasonLidClosed, "")
			})
		})
	}
}

func TestASleepNoticeBeforeTheFirstReadingIsRemembered(t *testing.T) {
	sleepTest(t, func(t *testing.T, f sleepFixture) {
		f.WillSleep()
		if state, _ := f.Watch(); state.Decided {
			t.Fatal("decided without a reading")
		}
		f.deliver(atHome)
		f.want(t, ModePaused, ReasonSleep, "")
	})
}

func TestNoClaimInABackgroundWakeBeforeAnythingWasReadInIt(t *testing.T) {
	sleepTest(t, func(t *testing.T, f sleepFixture) {
		f.deliver(atHome)
		f.mac.now.Store(WakeDark)
		if may, why := f.MayClaim(t.Context()); may || why != darkWakeDetail {
			t.Fatalf("may claim = %v (%q)", may, why)
		}
		// Without a sleep notice the background wake alone pauses too.
		f.deliver(atHome)
		f.want(t, ModePaused, ReasonSleep, "background wake")
		f.mac.now.Store(WakeFull)
		f.deliver(atHome)
		f.want(t, ModeWork, ReasonNone, "")
	})
}

func TestTheHoldIsShownInTheStateFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), stateFileName)
		f := startTracker(t, Settings{BatteryMinPercent: 30, StateFile: path})
		f.deliver(atHome)
		for _, held := range []bool{true, false} {
			f.SetKeepAwake(held)
			synctest.Wait()
			// A reading in between must not lose it.
			f.deliver(atHome)
			data, err := os.ReadFile(path)
			var file struct{ KeepAwake *bool }
			if err != nil || json.Unmarshal(data, &file) != nil || file.KeepAwake == nil || *file.KeepAwake != held {
				t.Fatalf("held %v: %s, %v", held, data, err)
			}
			if state, _ := f.Watch(); state.KeepAwake != held {
				t.Fatalf("state %+v", state)
			}
		}
	})
}
