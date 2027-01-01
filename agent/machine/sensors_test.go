// Tests what is made of the sensor values, and that sensors which fail or hang never touch the other signals.
package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheHottestSensorOfTheChipCounts(t *testing.T) {
	for name, row := range map[string]struct {
		sensors   []Sensor
		err       error
		want      float64
		anySensor bool
	}{
		"the chip, not the case":   {[]Sensor{{"PMU tdie1", 70}, {"PMU tdie2", 79.01}, {"PMU tdev1", 90}, {"PMU2 tdie1", 95}}, nil, 79.01, false},
		"one valid among garbage":  {[]Sensor{{"PMU tdie1", -5}, {"PMU tdie2", 200}, {"PMU tdie3", math.NaN()}, {"PMU tdie4", 61}, {"PMU tdie5", math.Inf(1)}}, nil, 61, false},
		"the highest valid value":  {[]Sensor{{"PMU tdie1", 150}, {"PMU tdie2", 150.1}}, nil, 150, false},
		"no sensor of the chip":    {[]Sensor{{"gas gauge battery", 34}, {"NAND CH0 temp", 44}, {"", -9201}}, nil, 44, true},
		"the chip gives garbage":   {[]Sensor{{"PMU tdie1", -9201}, {"PMU tdev1", 50}}, nil, 0, false},
		"zero is no value":         {[]Sensor{{"PMU tdie1", 0}, {"PMU tdie2", 0}}, nil, 0, false},
		"no sensors":               {nil, nil, 0, false},
		"a failed read":            {[]Sensor{{"PMU tdie1", 70}}, errNoRead, 0, false},
		"nothing but garbage left": {[]Sensor{{"NAND CH0 temp", math.NaN()}}, nil, 0, false},
	} {
		got := hottest(row.sensors, row.err)
		if got.celsius != row.want || got.anySensor != row.anySensor || (got.err == nil) != (row.want > 0) {
			t.Errorf("%s: %+v, want %v", name, got, row.want)
		}
	}
	for celsius, want := range map[float64]int{79.01: 79, 79.49: 79, 79.5: 80, 86.1: 86, 79: 79, 0: 0} {
		if got := wholeDegrees(celsius); got != want {
			t.Errorf("%v rounds to %d, want %d", celsius, got, want)
		}
	}
}

// warmSource is a fakeSource with a sensor.
type warmSource struct {
	*fakeSource
	mu      sync.Mutex
	sensors []Sensor
	err     error
	// hang, when set, holds every read until it is closed.
	hang  chan struct{}
	reads int
	// slept is how long the Mac has slept so far; stateFile, when set, is where the tracker writes.
	slept     time.Duration
	stateFile string
}

func (w *warmSource) Sensors() ([]Sensor, error) {
	w.mu.Lock()
	w.reads++
	hang, sensors, err := w.hang, w.sensors, w.err
	w.mu.Unlock()
	if hang != nil {
		<-hang
	}
	return sensors, err
}

func (w *warmSource) change(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *warmSource) set(celsius float64) {
	w.change(func() { w.sensors, w.err = []Sensor{{"PMU tdie1", celsius}}, nil })
}

type warmFixture struct {
	*trackerFixture
	warm *warmSource
}

// startWarm runs a tracker with a sensor at this temperature, beside signals that allow work.
func startWarm(t *testing.T, celsius float64, change func(*warmSource)) *warmFixture {
	t.Helper()
	f := &warmFixture{&trackerFixture{source: newFakeSource()}, nil}
	f.warm = &warmSource{fakeSource: f.source}
	f.warm.set(celsius)
	if change != nil {
		change(f.warm)
	}
	previous := log.Writer()
	log.SetOutput(&f.logged)
	f.Tracker = NewTracker(f.warm, Settings{BatteryMinPercent: 30, Heat: testLimits, StateFile: f.warm.stateFile})
	begin := time.Now()
	f.clock = func() Moment {
		f.warm.mu.Lock()
		defer f.warm.mu.Unlock()
		awake := time.Hour + time.Since(begin)
		return Moment{Continuous: awake + f.warm.slept, Awake: awake}
	}
	f.OnUpdate = func(State) { f.updates++ }
	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { f.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
		log.SetOutput(previous)
	})
	f.deliver(atHome)
	return f
}

// pass lets the time go by; the signals are read again in between, as by the real source.
func (f *warmFixture) pass(d time.Duration) {
	for ; d > 0; d -= rereadEvery {
		time.Sleep(min(d, rereadEvery))
		f.deliver(atHome)
	}
}

func (f *warmFixture) to(celsius float64) {
	f.warm.set(celsius)
	f.pass(sensorEvery)
}

// settle lets the smoothed temperature reach this one.
func (f *warmFixture) settle(celsius float64) {
	f.warm.set(celsius)
	f.pass(2 * time.Minute)
}

func TestTheTrackerFollowsTheTemperature(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 79.01, nil)
		f.want(t, ModeWork, ReasonNone, "")
		state, changed := f.Watch()
		if state.HottestC != 79.01 {
			t.Fatalf("hottest %v, want 79.01", state.HottestC)
		}
		updates := f.updates
		f.to(79.3)
		if f.updates != updates || isClosed(changed) {
			t.Error("the same rounded temperature is told")
		}
		f.to(82)
		if f.updates != updates+1 || isClosed(changed) {
			t.Error("another temperature must be an update and no change of the decision")
		}
		f.settle(96)
		f.want(t, ModeHold, ReasonHeat, "heat: started at 95 °C, now 96 °C")
		_, changed = f.Watch()
		f.warm.set(108)
		f.pass(14 * time.Second)
		f.want(t, ModeHold, ReasonHeat, "heat: throttled, started at 105 °C, now 105 °C")
		if state, _ := f.Watch(); !state.Decision.Throttle || !isClosed(changed) {
			t.Errorf("the throttle is not told: %+v", state)
		}
		f.pass(throttleLimit)
		f.want(t, ModePaused, ReasonHeat, "heat: started at 108 °C, now 108 °C")
		f.warm.set(70)
		f.pass(6 * time.Second) // now it is below 95 °C
		f.pass(heatResumeDelay - sensorEvery)
		f.want(t, ModePaused, ReasonHeat, "")
		f.pass(sensorEvery)
		f.want(t, ModeWork, ReasonNone, "")
		f.wantLog(t, "may work", "hold (heat): heat: started at 95 °C", "hold (heat): heat: throttled, started at 105 °C", "paused (heat): heat: started at 108 °C", "may work")
	})
}

func TestALostTemperatureIsLoggedOnceAndTheLevelStillProtects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 0, func(w *warmSource) { w.sensors, w.err = nil, errNoRead })
		f.pass(time.Minute)
		f.want(t, ModeWork, ReasonNone, "temperature unavailable")
		f.deliver(reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious))
		f.want(t, ModeHold, ReasonHeat, "level is serious; temperature unavailable")
		f.deliver(reading(LidOpen, PowerAC, 90, DisplayNo, ThermalCritical))
		f.want(t, ModePaused, ReasonHeat, "critical")
		f.deliver(atHome)
		f.to(60)
		f.pass(time.Minute)
		if state, _ := f.Watch(); state.HottestC != 60 || strings.Contains(state.Decision.Detail, "temperature") {
			t.Fatalf("read again: %+v", state)
		}
		f.warm.change(func() { f.warm.sensors = nil })
		f.pass(time.Minute)
		if state, _ := f.Watch(); state.HottestC != 0 {
			t.Fatalf("lost again: %+v", state)
		}
		var kept []string
		for line := range strings.Lines(f.logged.String()) {
			if strings.Contains(line, "agent: temperature unavailable") || strings.Contains(line, "read again") {
				kept = append(kept, line)
			}
		}
		if len(kept) != 3 || !strings.Contains(kept[0], "no read") || !strings.Contains(kept[1], "read again: 60 °C") || !strings.Contains(kept[2], "no temperature sensor") {
			t.Fatalf("logged %q", kept)
		}
	})
}

func TestSensorsThatHangHoldNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := make(chan struct{})
		f := startWarm(t, 100, func(w *warmSource) { w.hang = hang })
		if state, _ := f.Watch(); state.Decided {
			t.Errorf("decided before the first read ended: %+v", state)
		}
		f.pass(sensorReadLimit)
		f.want(t, ModeWork, ReasonNone, "temperature unavailable")
		f.pass(time.Hour)
		f.want(t, ModeWork, ReasonNone, "temperature unavailable")
		if state, _ := f.Watch(); state.HottestC != 0 {
			t.Errorf("a hanging read gives %v °C", state.HottestC)
		}
		f.deliver(inTheBag)
		f.want(t, ModePaused, ReasonLidClosed, "on battery")
		f.deliver(atHome)
		f.warm.change(func() {
			if f.warm.reads != 1 {
				t.Errorf("%d reads hang side by side", f.warm.reads)
			}
			f.warm.hang, f.warm.sensors = nil, []Sensor{{"PMU tdie1", 60}}
		})
		// What the old read gives, 100 °C, is an hour old.
		close(hang)
		f.pass(2 * sensorEvery)
		f.want(t, ModeWork, ReasonNone, "")
		if state, _ := f.Watch(); state.HottestC != 60 {
			t.Fatalf("after the hang: %+v", state)
		}
		for _, line := range []string{"no answer within 4s", "read again: 60 °C"} {
			if n := strings.Count(f.logged.String(), line); n != 1 {
				t.Errorf("%d lines with %q:\n%s", n, line, f.logged.String())
			}
		}
	})
}

func TestTheAgentStopsWhileTheSensorsHang(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &warmSource{fakeSource: newFakeSource(), hang: make(chan struct{})}
		defer close(source.hang)
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			NewTracker(source, Settings{BatteryMinPercent: 30}).Run(ctx)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if !isClosed(stopped) {
			t.Fatal("Run waits for the hanging sensors")
		}
	})
}

func TestAMacWithoutChipSensorsSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 0, func(w *warmSource) { w.sensors = []Sensor{{"NAND CH0 temp", 97}} })
		f.want(t, ModeHold, ReasonHeat, "the hottest of all sensors counts")
	})
}

func TestThePeakOfAJobIsTheHighestOfEach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 85, nil)
		f.settle(60)
		stop := f.RecordPeak()
		f.settle(70.2)
		f.to(150) // one sample moves it to 84.7
		f.settle(50)
		f.deliver(reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious))
		f.deliver(atHome)
		f.warm.change(func() { f.warm.err = errNoRead })
		f.pass(sensorEvery)
		if got := stop(); got != (Peak{HottestC: 85, Level: ThermalSerious}) {
			t.Errorf("peak %+v, want 85 and serious", got)
		}
		f.settle(90)
		if got := stop(); got.HottestC != 85 || len(f.peaks) != 0 {
			t.Errorf("after the end: %+v, %d records left", got, len(f.peaks))
		}
		if got := f.RecordPeak()(); got != (Peak{HottestC: 90, Level: ThermalNominal}) {
			t.Errorf("a short job sees %+v, want the current values", got)
		}
	})
	if got := NewTracker(newFakeSource(), Settings{}).RecordPeak()(); got != (Peak{Level: ThermalUnknown}) {
		t.Errorf("with nothing read: %+v", got)
	}
}

func TestTheStateFileShowsTheTemperature(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	synctest.Test(t, func(t *testing.T) {
		source := &warmSource{fakeSource: newFakeSource()}
		source.set(79.01)
		tracker := NewTracker(source, Settings{BatteryMinPercent: 30, StateFile: path})
		var logged bytes.Buffer
		previous := log.Writer()
		log.SetOutput(&logged)
		defer log.SetOutput(previous)
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { tracker.Run(ctx) })
		source.in <- atHome
		synctest.Wait()
		if state := readState(t, path); state["hottestC"] != 79.0 || state["sensors"] != "ok" {
			t.Errorf("readable: %v", state)
		}
		source.change(func() { source.err = errors.New("gone") })
		time.Sleep(sensorEvery)
		synctest.Wait()
		if state := readState(t, path); state["hottestC"] != nil || state["sensors"] != "unavailable" {
			t.Errorf("lost: %v", state)
		}
		cancel()
		running.Wait()
	})
	if data, err := (State{HottestC: 91}).Encode(30, time.Now()); err != nil || !json.Valid(data) || !strings.Contains(string(data), `"hottestC":91,"sensors":"ok"`) {
		t.Errorf("%s, %v", data, err)
	}
}

func TestNothingIsDecidedBeforeTheFirstSensorRead(t *testing.T) {
	broken := func(source *warmSource) { source.fail <- errors.New("refused") }
	for name, row := range map[string]struct {
		celsius float64
		err     error
		signals func(*warmSource)
		mode    Mode
		reason  Reason
		detail  string
	}{
		"hot":                {105, nil, nil, ModeHold, ReasonHeat, "heat: throttled, started at 105 °C"},
		"warm":               {95, nil, nil, ModeHold, ReasonHeat, "heat: started at 95 °C"},
		"cool":               {60, nil, nil, ModeWork, ReasonNone, "AC power"},
		"unavailable":        {0, errNoRead, nil, ModeWork, ReasonNone, "temperature unavailable"},
		"the signals failed": {60, nil, broken, ModePaused, ReasonLidClosed, "refused"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hang := make(chan struct{})
				f := startWarm(t, row.celsius, func(w *warmSource) { w.hang, w.err = hang, row.err })
				if row.signals != nil {
					row.signals(f.warm)
				}
				f.WillSleep()
				f.Woke()
				synctest.Wait()
				state, changed := f.Watch()
				if may, _ := f.MayClaim(t.Context()); may || state.Decided || f.updates != 0 || isClosed(changed) {
					t.Fatalf("before the read ended: may claim %v, %d updates, %+v", may, f.updates, state)
				}
				f.sleep = sleepNotice{}
				close(hang)
				synctest.Wait()
				f.want(t, row.mode, row.reason, row.detail)
				if !isClosed(changed) || f.updates != 1 {
					t.Errorf("told %v, %d updates", isClosed(changed), f.updates)
				}
			})
		})
	}
}
