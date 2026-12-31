// Tests the temperature limits: where they begin and end work, and how they go together with the other rules.
package machine

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var testLimits = HeatLimits{HoldC: 91, StopC: 99}

var errNoRead = errors.New("no read")

// guardRun gives a guard samples five seconds apart; it writes the mode after each: w(ork), h(old) or p(aused).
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
	return map[Mode]string{ModeWork: "w", ModeHold: "h", ModePaused: "p"}[g.apply(Decide(atHome, 30, false)).Mode]
}

func (g *guardRun) every5s(celsius ...float64) string {
	modes := ""
	for _, c := range celsius {
		modes += g.at(5*time.Second, c)
	}
	return modes
}

func TestTheLimitsBeginAtTheirExactValue(t *testing.T) {
	for celsius, want := range map[float64]string{60: "w", 90: "w", 90.99: "w", 91: "h", 98: "h", 98.99: "h", 99: "p", 120: "p"} {
		if got := newGuardRun().every5s(celsius); got != want {
			t.Errorf("%v °C: %s, want %s", celsius, got, want)
		}
	}
	if got := newGuardRun().every5s(91, 99, 95, 91, 88); got != "hpppp" {
		t.Errorf("a pause must not turn back into a hold: %s", got)
	}
}

func TestWorkResumesOnlyAfterTheWholeDelayBelowTheMargin(t *testing.T) {
	for _, hot := range []float64{91, 99} {
		g := newGuardRun()
		held := g.every5s(hot)
		if got := g.at(10*time.Minute, 88) + g.at(10*time.Minute, 88); got != held+held {
			t.Errorf("after %v °C, long at the margin itself: %s", hot, got)
		}
		if got := g.at(time.Second, 87) + g.at(heatResumeDelay-time.Second, 87.99); got != held+held {
			t.Errorf("after %v °C, a second too early: %s", hot, got)
		}
		if got := g.at(time.Second, 87); got != "w" {
			t.Errorf("after %v °C, cool for the delay: %s", hot, got)
		}
		g = newGuardRun()
		g.every5s(hot, 80)
		g.at(heatResumeDelay-time.Second, 88)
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
		"around hold":            {90.5, 91.2, "h"},
		"around stop":            {98.5, 99.2, "p"},
		"from resume to hold":    {86, 91, "h"},
		"from far below to stop": {70, 100, "p"},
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
	if got := g.every5s(100, 0, 0, 95, 0); got != "ppppp" {
		t.Errorf("a failed read ends the pause: %s", got)
	}
	if got := g.at(heatResumeDelay-time.Second, 0) + g.at(time.Second, 0); got != "pw" {
		t.Errorf("sensors that stay away: %s, want pw", got)
	}
}

func TestTheLimitsAndTheOtherRulesTogether(t *testing.T) {
	critical, serious := reading(LidOpen, PowerAC, 90, DisplayNo, ThermalCritical), reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious)
	low := batteryRun(20)[0]
	for name, row := range map[string]struct {
		signals   Signals
		celsius   float64
		mode      Mode
		reason    Reason
		keepAwake bool
		detail    string
	}{
		"nominal, over stop":       {atHome, 99.5, ModePaused, ReasonHeat, false, "heat: PMU tdie3 100 °C, the limit is 99 °C; work resumes after 1m0s below 88 °C"},
		"nominal, over hold":       {atHome, 91, ModeHold, ReasonHeat, true, "heat: PMU tdie3 91 °C, the limit is 91 °C"},
		"at a desk, over hold":     {atDesk, 95, ModeHold, ReasonHeat, false, "heat: PMU tdie3 95 °C"},
		"critical, cool":           {critical, 50, ModePaused, ReasonHeat, false, "critical"},
		"critical, over hold":      {critical, 95, ModePaused, ReasonHeat, false, "critical"},
		"serious, cool":            {serious, 50, ModeHold, ReasonHeat, true, "serious"},
		"serious, over hold":       {serious, 95, ModeHold, ReasonHeat, true, "serious"},
		"serious, over stop":       {serious, 99, ModePaused, ReasonHeat, false, "heat: PMU tdie3 99 °C"},
		"closed lid, over stop":    {inTheBag, 105, ModePaused, ReasonLidClosed, false, "the lid is closed"},
		"low battery, over stop":   {low, 105, ModePaused, ReasonHeat, false, "heat: PMU tdie3 105 °C"},
		"low battery, over hold":   {low, 95, ModePaused, ReasonBattery, false, "20 %"},
		"nothing readable, hot":    {Unknown(), 105, ModePaused, ReasonLidClosed, false, "cannot be read"},
		"cool, everything is fine": {atHome, 90, ModeWork, ReasonNone, true, "AC power"},
	} {
		g := heatGuard{limits: testLimits}
		g.sample(temperature{celsius: row.celsius, sensor: "PMU tdie3"}, time.Unix(1, 0))
		plain := Decide(row.signals, 30, false)
		d := g.apply(plain)
		if d.Mode != row.mode || d.Reason != row.reason || d.MayKeepAwake != row.keepAwake || !strings.Contains(d.Detail, row.detail) || d.BatteryLow != plain.BatteryLow {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestHeatSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	load := func(hold, stop string) (HeatLimits, error) {
		settings, err := Load(env(map[string]string{EnvHeatHold: hold, EnvHeatStop: stop}))
		return settings.Heat, err
	}
	for pair, want := range map[[2]string]HeatLimits{
		{"", ""}: {defaultHeatHoldC, defaultHeatStopC}, {"85", ""}: {85, defaultHeatStopC}, {"", "95"}: {defaultHeatHoldC, 95},
		{"40", "41"}: {40, 41}, {"109", "110"}: {109, 110},
	} {
		if got, err := load(pair[0], pair[1]); err != nil || got != want {
			t.Errorf("%q: %+v, %v; want %+v", pair, got, err, want)
		}
	}
	for pair, name := range map[[2]string]string{
		{"39", ""}: EnvHeatHold, {"111", "110"}: EnvHeatHold, {"off", ""}: EnvHeatHold, {"90.5", ""}: EnvHeatHold, {"+91", ""}: EnvHeatHold, {"0091", ""}: EnvHeatHold, {"0", ""}: EnvHeatHold,
		{"", "39"}: EnvHeatStop, {"", "111"}: EnvHeatStop, {"", "-1"}: EnvHeatStop, {"", " 99"}: EnvHeatStop,
		{"95", "95"}: EnvHeatHold, {"96", "95"}: EnvHeatStop, {"100", ""}: EnvHeatHold,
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
