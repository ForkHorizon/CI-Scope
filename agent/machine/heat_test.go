// Tests the temperature limits: where they begin and end work, and how they go together with the other rules.
package machine

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var testLimits = HeatLimits{HoldC: 95, StopC: 105}

var errNoRead = errors.New("no read")

// guardRun gives a guard samples five seconds apart; it writes the mode after each: w(ork), h(old), t(hrottled) or p(aused).
type guardRun struct {
	heatGuard
	now time.Time
}

func newGuardRun() *guardRun {
	return &guardRun{heatGuard: heatGuard{limits: testLimits}, now: time.Unix(1000, 0)}
}

func (g *guardRun) at(d time.Duration, celsius float64) string {
	g.now = g.now.Add(d)
	t := temperature{celsius: celsius}
	if celsius == 0 {
		t.err = errNoRead
	}
	g.sample(t, g.now)
	decision := g.apply(Decide(atHome, 30, false))
	if decision.Throttle {
		return "t"
	}
	return map[Mode]string{ModeWork: "w", ModeHold: "h", ModePaused: "p"}[decision.Mode]
}

func (g *guardRun) every5s(celsius ...float64) string {
	modes := ""
	for _, c := range celsius {
		modes += g.at(5*time.Second, c)
	}
	return modes
}

func TestTheLimitsBeginAtTheirExactValue(t *testing.T) {
	for celsius, want := range map[float64]string{60: "w", 94: "w", 94.99: "w", 95: "h", 104: "h", 104.99: "h", 105: "t", 120: "t"} {
		if got := newGuardRun().every5s(celsius); got != want {
			t.Errorf("%v °C: %s, want %s", celsius, got, want)
		}
	}
	if got := newGuardRun().every5s(95, 105, 104, 100, 94); got != "htttt" {
		t.Errorf("the throttle must stay until the chip is cool: %s", got)
	}
}

func TestJobsAreStoppedOnlyAfterAMinuteOfThrottlingAtTheLimit(t *testing.T) {
	g := newGuardRun()
	if got := g.every5s(106) + g.at(throttleLimit-time.Second, 105) + g.at(time.Second, 105); got != "ttp" {
		t.Errorf("a minute at the limit: %s, want ttp", got)
	}
	if got := g.every5s(120, 104, 100, 95); got != "pppp" {
		t.Errorf("a pause must not turn back into a hold: %s", got)
	}
	g = newGuardRun()
	g.every5s(106)
	if got := g.at(throttleLimit-time.Second, 104.9) + g.at(time.Second, 106) + g.at(throttleLimit-time.Second, 106) + g.at(time.Second, 106); got != "tttp" {
		t.Errorf("a sample below the limit must start the minute again: %s, want tttp", got)
	}
	g = newGuardRun()
	g.every5s(106)
	if got := g.at(throttleLimit/2, 0) + g.at(throttleLimit/2, 106); got != "tp" {
		t.Errorf("a failed read must not start the minute again: %s, want tp", got)
	}
}

func TestWorkResumesOnlyAfterTheWholeDelayBelowTheMargin(t *testing.T) {
	for _, hot := range []float64{95, 105} {
		g := newGuardRun()
		held := g.every5s(hot)
		if got := g.at(10*time.Minute, 95) + g.at(10*time.Minute, 95); got != held+held {
			t.Errorf("after %v °C, long at the hold limit itself: %s", hot, got)
		}
		if got := g.at(time.Second, 94) + g.at(heatResumeDelay-time.Second, 94.99); got != held+held {
			t.Errorf("after %v °C, a second too early: %s", hot, got)
		}
		if got := g.at(time.Second, 94); got != "w" {
			t.Errorf("after %v °C, cool for the delay: %s", hot, got)
		}
		g = newGuardRun()
		g.every5s(hot, 80)
		g.at(heatResumeDelay-time.Second, 95)
		if got := g.at(time.Second, 80) + g.at(heatResumeDelay-time.Second, 80) + g.at(time.Second, 80); got != held+held+"w" {
			t.Errorf("after %v °C, a spike must start the delay again: %s", hot, got)
		}
	}
}

func TestATemperatureThatSwingsAroundALimitDoesNotFlap(t *testing.T) {
	for name, row := range map[string]struct {
		low, high float64
		want      string
	}{
		"around hold":            {94.5, 95.2, "h"},
		"around stop":            {104.5, 105.2, "t"},
		"from cool to hold":      {80, 95, "h"},
		"from far below to stop": {70, 106, "t"},
	} {
		g, turns, last := newGuardRun(), 0, ""
		for i := range 720 { // an hour
			c := row.low
			if i%6 == 0 {
				c = row.high
			}
			if mode := g.every5s(c); mode != last {
				turns, last = turns+1, mode
			}
		}
		if turns != 1 || last != row.want {
			t.Errorf("%s: %d changes, at last %s; want one, to %s", name, turns, last, row.want)
		}
	}
}

func TestAMissingTemperatureNeverStopsWorkNorKeepsItStopped(t *testing.T) {
	if got := newGuardRun().every5s(0, 0, 80, 0); got != "wwww" {
		t.Errorf("unreadable from the start: %s", got)
	}
	g := newGuardRun()
	if got := g.every5s(106, 0, 0, 95, 0); got != "ttttt" {
		t.Errorf("a failed read ends the throttle: %s", got)
	}
	if got := g.at(heatResumeDelay-time.Second, 0) + g.at(time.Second, 0); got != "tw" {
		t.Errorf("sensors that stay away: %s, want tw", got)
	}
	g = newGuardRun()
	g.every5s(106, 0)
	g.at(heatResumeDelay, 0)
	if got := g.every5s(106, 106); got != "tt" {
		t.Errorf("hot again after that: %s, want a new minute of throttling", got)
	}
}

func TestTheLimitsAndTheOtherRulesTogether(t *testing.T) {
	critical, serious := reading(LidOpen, PowerAC, 90, DisplayNo, ThermalCritical), reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious)
	low := batteryRun(20)[0]
	const throttled, late = true, true
	for name, row := range map[string]struct {
		signals Signals
		celsius float64
		// late: the temperature has been there for a minute.
		late      bool
		mode      Mode
		reason    Reason
		throttle  bool
		keepAwake bool
		detail    string
	}{
		"over stop":                  {atHome, 105.5, false, ModeHold, ReasonHeat, throttled, true, "heat: throttled, started at 106 °C, now 106 °C, the limit is 105 °C; work resumes after 1m0s below 95 °C"},
		"over stop for long":         {atHome, 105.5, late, ModePaused, ReasonHeat, false, false, "heat: started at 106 °C, now 106 °C, not below 105 °C after 1m0s of throttling; work resumes after 1m0s below 95 °C"},
		"over hold":                  {atHome, 95, false, ModeHold, ReasonHeat, false, true, "heat: started at 95 °C, now 95 °C, the limit is 95 °C"},
		"over hold for long":         {atHome, 100, late, ModeHold, ReasonHeat, false, true, "heat: started at 100 °C, now 100 °C"},
		"at a desk, over hold":       {atDesk, 95, false, ModeHold, ReasonHeat, false, false, "heat: started at 95 °C, now 95 °C"},
		"critical, cool":             {critical, 50, false, ModePaused, ReasonHeat, false, false, "critical"},
		"critical, over hold":        {critical, 95, false, ModePaused, ReasonHeat, false, false, "critical"},
		"critical, over stop":        {critical, 106, false, ModePaused, ReasonHeat, false, false, "critical"},
		"serious, cool":              {serious, 50, false, ModeHold, ReasonHeat, false, true, "serious"},
		"serious, over hold":         {serious, 95, false, ModeHold, ReasonHeat, false, true, "serious"},
		"serious, over stop":         {serious, 105, false, ModeHold, ReasonHeat, throttled, true, "throttled, started at 105 °C"},
		"closed lid, over stop":      {inTheBag, 106, late, ModePaused, ReasonLidClosed, false, false, "the lid is closed"},
		"low battery, over stop":     {low, 106, false, ModePaused, ReasonBattery, false, false, "20 %"},
		"low battery, over for long": {low, 106, late, ModePaused, ReasonHeat, false, false, "started at 106 °C"},
		"nothing readable, hot":      {Unknown(), 106, late, ModePaused, ReasonLidClosed, false, false, "cannot be read"},
		"cool, everything is fine":   {atHome, 94, late, ModeWork, ReasonNone, false, true, "AC power"},
	} {
		g := heatGuard{limits: testLimits}
		g.sample(temperature{celsius: row.celsius}, time.Unix(1, 0))
		if row.late {
			g.sample(temperature{celsius: row.celsius}, time.Unix(1, 0).Add(throttleLimit))
		}
		plain := Decide(row.signals, 30, false)
		d := g.apply(plain)
		if d.Mode != row.mode || d.Reason != row.reason || d.Throttle != row.throttle || d.MayKeepAwake != row.keepAwake || !strings.Contains(d.Detail, row.detail) || d.BatteryLow != plain.BatteryLow {
			t.Errorf("%s: %+v", name, d)
		}
	}
	g := heatGuard{limits: testLimits}
	g.sample(temperature{celsius: 106}, time.Unix(1, 0))
	if d := asleep(g.apply(Decide(atHome, 30, false)), true, WakeFull); d.Throttle || d.Reason != ReasonSleep {
		t.Errorf("a sleeping Mac: %+v", d)
	}
}

func TestHeatSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	load := func(hold, stop string) (HeatLimits, error) {
		settings, err := Load(env(map[string]string{EnvHeatHold: hold, EnvHeatStop: stop}))
		return settings.Heat, err
	}
	for pair, want := range map[[2]string]HeatLimits{
		{"", ""}: {95, 105}, {"85", ""}: {85, defaultHeatStopC}, {"", "100"}: {defaultHeatHoldC, 100},
		{"40", "41"}: {40, 41}, {"109", "110"}: {109, 110},
	} {
		if got, err := load(pair[0], pair[1]); err != nil || got != want {
			t.Errorf("%q: %+v, %v; want %+v", pair, got, err, want)
		}
	}
	for pair, name := range map[[2]string]string{
		{"39", ""}: EnvHeatHold, {"111", "110"}: EnvHeatHold, {"off", ""}: EnvHeatHold, {"90.5", ""}: EnvHeatHold, {"+91", ""}: EnvHeatHold, {"0091", ""}: EnvHeatHold, {"0", ""}: EnvHeatHold,
		{"", "39"}: EnvHeatStop, {"", "111"}: EnvHeatStop, {"", "-1"}: EnvHeatStop, {"", " 99"}: EnvHeatStop,
		{"95", "95"}: EnvHeatHold, {"96", "95"}: EnvHeatStop, {"105", ""}: EnvHeatHold, {"", "95"}: EnvHeatStop,
	} {
		if got, err := load(pair[0], pair[1]); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%q: %+v, %v; want an error naming %s", pair, got, err, name)
		}
		if pair[0] == "39" || pair[1] == "111" {
			if _, err := load(pair[0], pair[1]); err == nil || !strings.Contains(err.Error(), "from 40 to 110") {
				t.Errorf("%q: %v; want the allowed range in it", pair, err)
			}
		}
	}
	if _, err := Load(env(map[string]string{EnvBatteryMin: "1"})); err == nil {
		t.Error("Load accepts a wrong battery minimum")
	}
}

func TestATrackerWithoutValidLimitsTakesTheDefaults(t *testing.T) {
	want := HeatLimits{HoldC: defaultHeatHoldC, StopC: defaultHeatStopC}
	for _, limits := range []HeatLimits{{}, {HoldC: 99, StopC: 91}, {HoldC: 500, StopC: 501}, {HoldC: 1, StopC: 99}} {
		if got := NewTracker(newFakeSource(), Settings{Heat: limits}).heat.guard.limits; got != want {
			t.Errorf("%+v gives %+v", limits, got)
		}
	}
	if got := NewTracker(newFakeSource(), Settings{Heat: HeatLimits{50, 60}}).heat.guard.limits; got != (HeatLimits{50, 60}) {
		t.Errorf("valid limits became %+v", got)
	}
}
