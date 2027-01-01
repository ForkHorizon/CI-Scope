// Tests the smoothed temperature: its formula, what starts it again, what follows from it, and a replay of a real Mac.
package machine

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// smoothRun feeds a smoother on a clock of its own.
type smoothRun struct {
	smoother
	now    time.Time
	moment Moment
}

func newSmoothRun(celsius float64) *smoothRun {
	s := &smoothRun{now: time.Unix(1000, 0), moment: Moment{Continuous: 10 * time.Hour, Awake: 4 * time.Hour}}
	s.after(0, celsius)
	return s
}

func (s *smoothRun) after(d time.Duration, celsius float64) float64 {
	s.now = s.now.Add(d)
	s.moment.Continuous += d
	s.moment.Awake += d
	return s.take(temperature{celsius: celsius, at: s.now, moment: s.moment})
}

func near(got, want float64) bool { return math.Abs(got-want) < 0.001 }

func TestTheTemperatureMovesByTheShareOfTheRealTime(t *testing.T) {
	for passed, want := range map[time.Duration]float64{
		0: 80, 500 * time.Millisecond: 80.9754, 2 * time.Second: 83.6254, 7 * time.Second: 90.0683, 10 * time.Second: 92.6424, smoothingGap: 99.0043,
	} {
		if got := newSmoothRun(80).after(passed, 100); !near(got, want) {
			t.Errorf("after %v: %.4f, want %.4f", passed, got, want)
		}
	}
	split, whole := newSmoothRun(80), newSmoothRun(80)
	split.after(300*time.Millisecond, 100)
	split.after(2700*time.Millisecond, 100)
	if got, want := split.after(time.Second, 100), whole.after(4*time.Second, 100); !near(got, want) {
		t.Errorf("uneven steps give %.4f, one step %.4f", got, want)
	}
}

func TestAShortSpikeHardlyMovesTheTemperature(t *testing.T) {
	s := newSmoothRun(88)
	if top := s.after(time.Second, 93.3); top-88 >= 1 {
		t.Errorf("5.3 °C for a second move it by %.2f °C", top-88)
	}
	if top := newSmoothRun(88).after(sensorEvery, 93.3); top-88 >= 1 {
		t.Errorf("one sample of 5.3 °C moves it by %.2f °C", top-88)
	}
}

func TestASteadyHeatReachesTheStopLimitInTime(t *testing.T) {
	s, took := newSmoothRun(90), time.Duration(0)
	for s.after(sensorEvery, 106) < defaultHeatStopC {
		took += sensorEvery
	}
	took += sensorEvery
	t.Logf("from 90 °C at a steady 106 °C: 105 °C after %v", took)
	if took != 28*time.Second {
		t.Errorf("took %v, want 28s", took)
	}
}

func TestAGapOrASleepStartsTheTemperatureAgain(t *testing.T) {
	if got := newSmoothRun(80).after(smoothingGap+time.Millisecond, 50); got != 50 {
		t.Errorf("after a gap: %v", got)
	}
	s := newSmoothRun(80)
	s.moment.Continuous += 2 * time.Second
	if got := s.after(sensorEvery, 50); got != 50 {
		t.Errorf("after a sleep of 2 s: %v", got)
	}
	s = newSmoothRun(80)
	s.moment = Moment{}
	if got := s.take(temperature{celsius: 100, at: s.now.Add(sensorEvery)}); !near(got, 83.6254) {
		t.Errorf("without the clocks of the Mac: %v", got)
	}
}

func TestAFailedReadKeepsTheSmoothedTemperature(t *testing.T) {
	h, begin := heat{guard: heatGuard{limits: testLimits}}, time.Unix(1000, 0)
	h.sample(temperature{celsius: 80, at: begin}, begin)
	h.sample(temperature{err: errNoRead}, begin.Add(2*time.Second))
	if h.hottestC != 0 || h.rawC != 0 || !h.sampledAt.IsZero() || !h.lost {
		t.Errorf("a failed read shows %+v", h)
	}
	h.sample(temperature{celsius: 100, at: begin.Add(4 * time.Second)}, begin.Add(4*time.Second))
	if !near(h.hottestC, 86.5936) || h.rawC != 100 {
		t.Errorf("after a failed read: %v (sensor %v), want 86.5936", h.hottestC, h.rawC)
	}
}

func TestTheLimitsFollowTheSmoothedTemperature(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 90, nil)
		f.to(108) // T is 93.3
		f.want(t, ModeWork, ReasonNone, "")
		f.settle(90)
		f.warm.set(106)
		f.pass(10 * time.Second)
		f.want(t, ModeHold, ReasonHeat, "heat: started at 95 °C, now 100 °C")
		f.pass(16 * time.Second)
		if state, _ := f.Watch(); state.Decision.Throttle {
			t.Errorf("throttled at %v °C", state.HottestC)
		}
		f.pass(sensorEvery)
		f.want(t, ModeHold, ReasonHeat, "heat: throttled, started at 105 °C")
		f.pass(throttleLimit - sensorEvery)
		f.want(t, ModeHold, ReasonHeat, "heat: throttled")
		f.pass(sensorEvery)
		f.want(t, ModePaused, ReasonHeat, "heat: started at 106 °C")
		f.to(80) // T is 101.3: the sensor alone is cool
		f.pass(heatResumeDelay)
		f.want(t, ModePaused, ReasonHeat, "started at 106 °C, now 80 °C")
		f.pass(3 * sensorEvery)
		f.want(t, ModeWork, ReasonNone, "")
	})
}

func TestASleepOfTheMacStartsTheTrackedTemperatureAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 90, nil)
		f.to(60)
		if state, _ := f.Watch(); !near(state.HottestC, 84.5619) {
			t.Fatalf("awake: %v", state.HottestC)
		}
		f.warm.change(func() { f.warm.slept = 5 * time.Second })
		f.to(50)
		if state, _ := f.Watch(); state.HottestC != 50 {
			t.Fatalf("after a sleep: %v", state.HottestC)
		}
	})
}

func TestTheStateFileIsWrittenAtEverySample(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	synctest.Test(t, func(t *testing.T) {
		f := startWarm(t, 96.44, func(w *warmSource) { w.stateFile = path })
		began := time.Now().UnixMilli()
		for i := range 10 {
			state, now := readState(t, path), float64(began+int64(i)*sensorEvery.Milliseconds())
			for key, want := range map[string]any{"sampledAt": now, "updatedAt": now, "hottestC": 96.0, "smoothedC": 96.4, "rawHottestC": 96.4,
				"heatHoldC": 95.0, "heatStopC": 105.0, "heatSince": float64(began), "heatStartedC": 96.4} {
				if state[key] != want {
					t.Fatalf("sample %d: %s is %v, want %v", i, key, state[key], want)
				}
			}
			f.pass(sensorEvery)
		}
		f.to(100)
		if state := readState(t, path); state["rawHottestC"] != 100.0 || state["smoothedC"] != 97.1 || state["hottestC"] != 97.0 {
			t.Errorf("after a jump of the sensor: %v", state)
		}
		f.settle(60)
		state := readState(t, path)
		if state["heatSince"] != nil || state["heatStartedC"] != nil || state["mode"] != "work" || state["heatHoldC"] != 95.0 {
			t.Errorf("cool: %v", state)
		}
		f.deliver(reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious))
		if state := readState(t, path); state["heatSince"] != state["since"] || state["heatStartedC"] != nil {
			t.Errorf("the level alone: %v", state)
		}
		f.warm.change(func() { f.warm.err = errNoRead })
		f.pass(sensorEvery)
		if state := readState(t, path); state["sampledAt"] != nil || state["smoothedC"] != nil || state["rawHottestC"] != nil || state["sensors"] != "unavailable" {
			t.Errorf("unreadable: %v", state)
		}
	})
}

func TestAShownTemperatureNeverReachesALimitBeforeTheExactOne(t *testing.T) {
	for celsius, want := range map[float64]struct {
		whole  int
		tenths float64
	}{
		94.4: {94, 94.4}, 94.5: {94, 94.5}, 94.94: {94, 94.9}, 94.96: {94, 94.9}, 94.999: {94, 94.9}, 95: {95, 95}, 95.6: {96, 95.6},
		104.4: {104, 104.4}, 104.96: {104, 104.9}, 105: {105, 105}, 105.5: {106, 105.5},
	} {
		g := heatGuard{limits: testLimits}
		g.sample(temperature{celsius: 106}, time.Unix(1, 0))
		g.sample(temperature{celsius: celsius}, time.Unix(3, 0))
		detail := g.apply(Decide(atHome, 30, false)).Detail
		if now := fmt.Sprintf("started at 106 °C, now %d °C,", want.whole); !strings.Contains(detail, now) {
			t.Errorf("%v: %q, want %q", celsius, detail, now)
		}
		state := State{HottestC: celsius, Heat: HeatState{Limits: testLimits, StartedC: celsius}}
		data, err := state.Encode(30, time.Unix(3, 0))
		var file stateFile
		if err = errors.Join(err, json.Unmarshal(data, &file)); err != nil || *file.HottestC != want.whole || file.SmoothedC != want.tenths || file.HeatStartedC != want.tenths {
			t.Errorf("%v: %s, %v; want %v", celsius, data, err, want)
		}
		peak := Peak{}
		peak.add(state)
		if peak.HottestC != want.whole {
			t.Errorf("%v: the maximum of a job is %d, want %d", celsius, peak.HottestC, want.whole)
		}
	}
	g := heatGuard{limits: testLimits}
	g.sample(temperature{celsius: 104.96}, time.Unix(1, 0))
	if d := g.apply(Decide(atHome, 30, false)); d.Throttle || !strings.Contains(d.Detail, "started at 104 °C, now 104 °C") {
		t.Errorf("a hold that begins just below the stop limit: %+v", d)
	}
}

type change struct{ p95, top float64 }

func changes(values []float64) change {
	var steps []float64
	for i := 1; i < len(values); i++ {
		steps = append(steps, math.Abs(values[i]-values[i-1]))
	}
	slices.Sort(steps)
	return change{steps[len(steps)*95/100], steps[len(steps)-1]}
}

func turnsOfWholeDegrees(values []float64) (n int) {
	for i := 1; i < len(values); i++ {
		if wholeDegrees(values[i]) != wholeDegrees(values[i-1]) {
			n++
		}
	}
	return n
}

// testdata/hottest-1hz.csv is the hottest PMU tdie sensor of a working M5 MacBook, once a second for nine minutes.
// `go test -run ReplayOfTheSensors -v` prints the numbers.
func TestReplayOfTheSensorsOfAWorkingMac(t *testing.T) {
	file, err := os.Open(filepath.Join("testdata", "hottest-1hz.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows) < 500 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	var s smoother
	var raw, smooth []float64
	for i := 1; i < len(rows); i += 2 {
		ms, err1 := strconv.ParseInt(rows[i][0], 10, 64)
		celsius, err2 := strconv.ParseFloat(rows[i][1], 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("row %d: %v", i, rows[i])
		}
		raw, smooth = append(raw, celsius), append(smooth, s.take(temperature{celsius: celsius, at: time.UnixMilli(ms)}))
	}
	before, after := changes(raw), changes(smooth)
	t.Logf("%d updates; sensor: p95 %.2f, max %.2f °C, %d changes of the whole degree; smoothed: p95 %.2f, max %.2f °C, %d changes",
		len(raw), before.p95, before.top, turnsOfWholeDegrees(raw), after.p95, after.top, turnsOfWholeDegrees(smooth))
	if after.p95 >= 0.5 || after.p95 >= before.p95/2 {
		t.Errorf("p95 of the change per update is %.2f °C (sensor %.2f), want below 0.5", after.p95, before.p95)
	}
}
