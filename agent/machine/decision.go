// Decides from one reading of the signals whether the agent may work.
package machine

import "fmt"

// Mode is what the agent may do.
type Mode string

// Reason says why the agent does not work.
type Reason string

const (
	// ModeWork takes jobs.
	ModeWork Mode = "work"
	// ModeHold takes no new job; what runs may finish.
	ModeHold Mode = "hold"
	// ModePaused takes no job and stops what runs.
	ModePaused Mode = "paused"

	ReasonNone      Reason = ""
	ReasonLidClosed Reason = "lid-closed"
	ReasonBattery   Reason = "battery"
	ReasonHeat      Reason = "heat"
	// ReasonSleep is never decided from the signals: it follows from the Mac's sleep notice and its background wakes.
	ReasonSleep Reason = "sleep"

	// batteryResumeMargin keeps a charge that jitters around the minimum from starting and stopping jobs.
	batteryResumeMargin = 2
)

// Decision is what the agent may do now, and why.
type Decision struct {
	Mode   Mode
	Reason Reason
	// Detail is one line for a person.
	Detail string
	// MayKeepAwake says whether the Mac may be kept awake for a job.
	MayKeepAwake bool
	// Throttle says that the running jobs must be slowed down; only ever set in ModeHold.
	Throttle bool
	// BatteryLow is handed to the next Decide: once low, the charge must rise above the minimum by the margin.
	BatteryLow bool
}

// Decide is a pure function. batteryLow is BatteryLow of the decision before. A signal that cannot be read never lets
// work start, and no setting but the battery minimum takes part.
func Decide(s Signals, batteryMinPercent int, batteryLow bool) Decision {
	low := batteryIsLow(s, batteryMinPercent, batteryLow)
	result := func(mode Mode, reason Reason, detail string) Decision {
		return Decision{Mode: mode, Reason: reason, Detail: detail, BatteryLow: low,
			MayKeepAwake: mode != ModePaused && s.Lid == LidOpen}
	}
	if detail := lidPause(s); detail != "" {
		return result(ModePaused, ReasonLidClosed, detail)
	}
	if s.Thermal == ThermalCritical {
		return result(ModePaused, ReasonHeat, "the system thermal level is critical")
	}
	if s.Power == PowerBattery {
		if !percentKnown(s) {
			return result(ModePaused, ReasonBattery, "on battery, and its charge cannot be read")
		}
		if low {
			return result(ModePaused, ReasonBattery, fmt.Sprintf("on battery at %d %%; work resumes at %d %% or on AC power", s.BatteryPercent, batteryMinPercent+batteryResumeMargin))
		}
	}
	if s.Thermal == ThermalSerious {
		return result(ModeHold, ReasonHeat, "the system thermal level is serious")
	}
	switch {
	case s.Lid == LidClosed:
		return result(ModeWork, ReasonNone, "the lid is closed at a desk: AC power and an external display")
	case s.Power == PowerBattery:
		return result(ModeWork, ReasonNone, fmt.Sprintf("the lid is open, on battery at %d %%", s.BatteryPercent))
	}
	return result(ModeWork, ReasonNone, "the lid is open, on AC power")
}

const darkWakeDetail = "the Mac is in a background wake; work goes on after a full wake"

// asleep pauses a Mac that is about to sleep, sleeps or is only half awake. A pause with another reason keeps it.
func asleep(d Decision, announced bool, wake Wake) Decision {
	if d.Mode == ModePaused || !announced && wake != WakeDark {
		return d
	}
	d.Mode, d.Reason, d.MayKeepAwake, d.Throttle = ModePaused, ReasonSleep, false, false
	d.Detail = "the Mac goes to sleep; work goes on after a full wake"
	if wake == WakeDark {
		d.Detail = darkWakeDetail
	}
	return d
}

// lidPause says why the lid rule forbids work, or "" when it allows it.
func lidPause(s Signals) string {
	powerKnown := s.Power == PowerAC || s.Power == PowerBattery
	switch {
	case s.Lid != LidOpen && s.Lid != LidClosed:
		return "the lid cannot be read or this machine has no lid sensor, treated as closed"
	case s.Lid == LidClosed && !powerKnown:
		return "the lid is closed and the power source cannot be read"
	case s.Lid == LidClosed && s.Power == PowerBattery:
		return "the lid is closed, on battery"
	case s.Lid == LidClosed && s.ExternalDisplay == DisplayNo:
		return "the lid is closed without an external display"
	case s.Lid == LidClosed && s.ExternalDisplay != DisplayYes:
		return "the lid is closed and no real external display could be confirmed"
	case !powerKnown:
		return "the power source cannot be read, treated as a closed lid"
	}
	switch s.Thermal {
	case ThermalNominal, ThermalFair, ThermalSerious, ThermalCritical:
		return ""
	}
	return "the thermal level cannot be read, treated as a closed lid"
}

func percentKnown(s Signals) bool { return s.BatteryPercent >= 0 && s.BatteryPercent <= 100 }

func batteryIsLow(s Signals, minimum int, wasLow bool) bool {
	switch {
	case s.Power == PowerAC:
		return false
	case s.Power != PowerBattery:
		return wasLow
	case !percentKnown(s):
		// Every battery pause ends the same way, also one for an unreadable charge.
		return true
	case wasLow:
		return s.BatteryPercent < minimum+batteryResumeMargin
	}
	return s.BatteryPercent <= minimum
}
