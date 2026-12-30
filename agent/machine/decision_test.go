// Tests the decision against the owner's table, over every combination of the signals.
package machine

import (
	"fmt"
	"strings"
	"testing"
)

func reading(lid Lid, power Power, percent int, display Display, thermal Thermal) Signals {
	return Signals{Lid: lid, Power: power, BatteryPercent: percent, ExternalDisplay: display, Thermal: thermal}
}

func TestDecisionTable(t *testing.T) {
	const ok = ThermalNominal
	for name, row := range map[string]struct {
		signals   Signals
		mode      Mode
		reason    Reason
		keepAwake bool
		detail    string
	}{
		"open, AC":                        {reading(LidOpen, PowerAC, 80, DisplayNo, ok), ModeWork, ReasonNone, true, "AC power"},
		"open, AC, empty battery":         {reading(LidOpen, PowerAC, 0, DisplayUnknown, ThermalFair), ModeWork, ReasonNone, true, "AC power"},
		"open, AC, no battery reading":    {reading(LidOpen, PowerAC, PercentUnknown, DisplayYes, ok), ModeWork, ReasonNone, true, "AC power"},
		"open, battery above":             {reading(LidOpen, PowerBattery, 31, DisplayNo, ok), ModeWork, ReasonNone, true, "31 %"},
		"open, battery full":              {reading(LidOpen, PowerBattery, 100, DisplayNo, ok), ModeWork, ReasonNone, true, "100 %"},
		"open, battery at the minimum":    {reading(LidOpen, PowerBattery, 30, DisplayNo, ok), ModePaused, ReasonBattery, false, "resumes at 32 %"},
		"open, battery below":             {reading(LidOpen, PowerBattery, 29, DisplayYes, ok), ModePaused, ReasonBattery, false, "29 %"},
		"open, battery empty":             {reading(LidOpen, PowerBattery, 0, DisplayNo, ok), ModePaused, ReasonBattery, false, "0 %"},
		"open, battery unreadable":        {reading(LidOpen, PowerBattery, PercentUnknown, DisplayNo, ok), ModePaused, ReasonBattery, false, "cannot be read"},
		"open, battery nonsense":          {reading(LidOpen, PowerBattery, 101, DisplayNo, ok), ModePaused, ReasonBattery, false, "cannot be read"},
		"open, power unknown":             {reading(LidOpen, PowerUnknown, 80, DisplayYes, ok), ModePaused, ReasonLidClosed, false, "power source cannot be read"},
		"closed, AC, display":             {reading(LidClosed, PowerAC, 80, DisplayYes, ok), ModeWork, ReasonNone, false, "at a desk"},
		"closed, AC, no display":          {reading(LidClosed, PowerAC, 80, DisplayNo, ok), ModePaused, ReasonLidClosed, false, "without an external display"},
		"closed, AC, display unknown":     {reading(LidClosed, PowerAC, 80, DisplayUnknown, ok), ModePaused, ReasonLidClosed, false, "no real external display"},
		"closed, battery, display":        {reading(LidClosed, PowerBattery, 90, DisplayYes, ok), ModePaused, ReasonLidClosed, false, "on battery"},
		"closed, power unknown, display":  {reading(LidClosed, PowerUnknown, 90, DisplayYes, ok), ModePaused, ReasonLidClosed, false, "power source cannot be read"},
		"lid unknown":                     {reading(LidUnknown, PowerAC, 90, DisplayYes, ok), ModePaused, ReasonLidClosed, false, "no lid sensor"},
		"lid never set":                   {Signals{Power: PowerAC, ExternalDisplay: DisplayYes, Thermal: ok}, ModePaused, ReasonLidClosed, false, "lid cannot be read"},
		"heat unknown":                    {reading(LidOpen, PowerAC, 90, DisplayNo, ThermalUnknown), ModePaused, ReasonLidClosed, false, "thermal level cannot be read"},
		"heat unknown at a desk":          {reading(LidClosed, PowerAC, 90, DisplayYes, ThermalUnknown), ModePaused, ReasonLidClosed, false, "thermal level cannot be read"},
		"serious":                         {reading(LidOpen, PowerAC, 90, DisplayNo, ThermalSerious), ModeHold, ReasonHeat, true, "serious"},
		"serious at a desk":               {reading(LidClosed, PowerAC, 90, DisplayYes, ThermalSerious), ModeHold, ReasonHeat, false, "serious"},
		"critical":                        {reading(LidOpen, PowerAC, 90, DisplayNo, ThermalCritical), ModePaused, ReasonHeat, false, "critical"},
		"critical at a desk":              {reading(LidClosed, PowerAC, 90, DisplayYes, ThermalCritical), ModePaused, ReasonHeat, false, "critical"},
		"closed and critical":             {reading(LidClosed, PowerBattery, 90, DisplayNo, ThermalCritical), ModePaused, ReasonLidClosed, false, "lid is closed"},
		"low battery and critical":        {reading(LidOpen, PowerBattery, 20, DisplayNo, ThermalCritical), ModePaused, ReasonHeat, false, "critical"},
		"low battery and serious":         {reading(LidOpen, PowerBattery, 20, DisplayNo, ThermalSerious), ModePaused, ReasonBattery, false, "20 %"},
		"unreadable battery and serious":  {reading(LidOpen, PowerBattery, PercentUnknown, DisplayNo, ThermalSerious), ModePaused, ReasonBattery, false, "cannot be read"},
		"unreadable battery and critical": {reading(LidOpen, PowerBattery, PercentUnknown, DisplayNo, ThermalCritical), ModePaused, ReasonHeat, false, "critical"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Decide(row.signals, 30, false)
			if got.Mode != row.mode || got.Reason != row.reason || got.MayKeepAwake != row.keepAwake || !strings.Contains(got.Detail, row.detail) {
				t.Fatalf("got %+v; want %s %q, keep awake %v, detail with %q", got, row.mode, row.reason, row.keepAwake, row.detail)
			}
		})
	}
}

// eachCombination calls check with every combination of the signals, each also with the battery flag set.
func eachCombination(check func(s Signals, wasLow bool)) int {
	n := 0
	for _, lid := range []Lid{LidOpen, LidClosed, LidUnknown, ""} {
		for _, power := range []Power{PowerAC, PowerBattery, PowerUnknown, ""} {
			for _, percent := range []int{PercentUnknown, 0, 29, 30, 31, 32, 100, 101} {
				for _, display := range []Display{DisplayYes, DisplayNo, DisplayUnknown, ""} {
					for _, thermal := range []Thermal{ThermalNominal, ThermalFair, ThermalSerious, ThermalCritical, ThermalUnknown, ""} {
						for _, wasLow := range []bool{false, true} {
							check(Signals{Lid: lid, Power: power, BatteryPercent: percent, ExternalDisplay: display, Thermal: thermal}, wasLow)
							n++
						}
					}
				}
			}
		}
	}
	return n
}

// broken names a rule that the decision breaks, or "".
func broken(s Signals, d Decision) string {
	unknown := (s.Lid != LidOpen && s.Lid != LidClosed) || (s.Power != PowerAC && s.Power != PowerBattery) || s.Thermal == ThermalUnknown || s.Thermal == ""
	desk := s.Power == PowerAC && s.ExternalDisplay == DisplayYes
	switch {
	case s.Lid == LidClosed && !desk && (d.Mode != ModePaused || d.Reason != ReasonLidClosed):
		return "a closed lid away from a desk pauses as lid-closed"
	case unknown && (d.Mode != ModePaused || d.Reason != ReasonLidClosed):
		return "an unreadable lid, power or heat pauses as lid-closed"
	case s.Power == PowerBattery && s.BatteryPercent <= 30 && d.Mode != ModePaused:
		return "a low or unreadable battery pauses"
	case (s.Thermal == ThermalSerious || s.Thermal == ThermalCritical) && d.Mode == ModeWork:
		return "a hot Mac takes no job"
	case d.MayKeepAwake && (s.Lid != LidOpen || d.Mode == ModePaused):
		return "only an open lid that is not paused may keep the Mac awake"
	case (d.Mode == ModeWork) != (d.Reason == ReasonNone):
		return "a reason is given exactly when there is no work"
	case d.Reason == ReasonSleep:
		return "sleep is never decided from the signals"
	case d.Detail == "" || strings.Contains(d.Detail, "\n"):
		return "the detail is one line"
	}
	return ""
}

func TestRulesHoldForEveryCombination(t *testing.T) {
	works := 0
	total := eachCombination(func(s Signals, wasLow bool) {
		d := Decide(s, 30, wasLow)
		if d.Mode == ModeWork {
			works++
		}
		if rule := broken(s, d); rule != "" {
			t.Errorf("%+v, was low %v: %+v breaks %q", s, wasLow, d, rule)
		}
	})
	if works == 0 || works == total {
		t.Fatalf("%d of %d combinations work", works, total)
	}
}

func TestWorkResumesAfterALowBatteryOnlyWithAMarginOrOnACPower(t *testing.T) {
	for _, step := range []struct {
		name    string
		signals []Signals
		want    []Mode
	}{
		{"by charge", batteryRun(31, 30, 31, 30, 31, 32, 31, 30), []Mode{ModeWork, ModePaused, ModePaused, ModePaused, ModePaused, ModeWork, ModeWork, ModePaused}},
		{"by AC power at any charge", append(batteryRun(30), reading(LidOpen, PowerAC, 5, DisplayNo, ThermalNominal)), []Mode{ModePaused, ModeWork}},
		{"not by a closed and opened lid", append(append(batteryRun(30), reading(LidClosed, PowerBattery, 31, DisplayNo, ThermalNominal)), batteryRun(31, 32)...), []Mode{ModePaused, ModePaused, ModePaused, ModeWork}},
		{"not by an unreadable charge or power", append(append(batteryRun(30, PercentUnknown), Unknown()), batteryRun(31)...), []Mode{ModePaused, ModePaused, ModePaused, ModePaused}},
		{"with the margin also after an unreadable charge", batteryRun(31, PercentUnknown, 31, 32), []Mode{ModeWork, ModePaused, ModePaused, ModeWork}},
	} {
		t.Run(step.name, func(t *testing.T) {
			low := false
			var got []Mode
			for _, s := range step.signals {
				d := Decide(s, 30, low)
				low = d.BatteryLow
				got = append(got, d.Mode)
			}
			if fmt.Sprint(got) != fmt.Sprint(step.want) {
				t.Fatalf("got %v, want %v", got, step.want)
			}
		})
	}
}

func batteryRun(percents ...int) []Signals {
	var run []Signals
	for _, percent := range percents {
		run = append(run, reading(LidOpen, PowerBattery, percent, DisplayNo, ThermalNominal))
	}
	return run
}
