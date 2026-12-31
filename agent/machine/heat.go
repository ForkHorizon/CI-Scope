// The temperature limits: at which chip temperature the agent takes no new job, stops what runs, and works again.
package machine

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

// The proposal of the measurement of 2026-12-31 (task 040), awaiting the owner's confirmation. It saw 87.9 °C at most, in
// only 51 s of continuous full load and still rising.
const (
	defaultHeatHoldC = 91
	defaultHeatStopC = 99
	heatResumeMargin = 3
	heatResumeDelay  = time.Minute
)

const (
	// EnvHeatHold and EnvHeatStop move the two limits, in °C. No value turns them off.
	EnvHeatHold = "CI_SCOPE_HEAT_HOLD_C"
	EnvHeatStop = "CI_SCOPE_HEAT_STOP_C"

	lowestHeatLimit  = 40
	highestHeatLimit = 110
)

// HeatLimits are the chip temperatures in °C from which the agent takes no new job (HoldC) and stops what runs (StopC).
type HeatLimits struct{ HoldC, StopC int }

func (l HeatLimits) valid() bool {
	return l.HoldC >= lowestHeatLimit && l.HoldC < l.StopC && l.StopC <= highestHeatLimit
}

func loadHeatLimits(getenv func(string) string) (HeatLimits, error) {
	limits := HeatLimits{HoldC: defaultHeatHoldC, StopC: defaultHeatStopC}
	for name, limit := range map[string]*int{EnvHeatHold: &limits.HoldC, EnvHeatStop: &limits.StopC} {
		value := getenv(name)
		if value == "" {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil || strconv.Itoa(n) != value || n < lowestHeatLimit || n > highestHeatLimit {
			return HeatLimits{}, fmt.Errorf("%s must be a whole number from %d to %d, not %q", name, lowestHeatLimit, highestHeatLimit, value)
		}
		*limit = n
	}
	if !limits.valid() {
		return HeatLimits{}, fmt.Errorf("%s (%d) must be below %s (%d)", EnvHeatHold, limits.HoldC, EnvHeatStop, limits.StopC)
	}
	return limits, nil
}

// heatGuard remembers that a limit was reached until the chip has been cool for heatResumeDelay, so a temperature that
// swings around a limit does not start and stop work.
type heatGuard struct {
	limits HeatLimits
	// mode is ModeHold or ModePaused after a limit was reached, else "".
	mode    Mode
	reached temperature
	// coolSince is the first of the cool samples in a row; zero when the last one was not cool.
	coolSince time.Time
}

// sample takes one temperature. An unreadable one never begins a hold or a pause. It counts as cool for one that has
// begun: a single failed read does not end it, and sensors that stay away do not keep it.
func (g *heatGuard) sample(t temperature, now time.Time) {
	readable := t.err == nil
	switch {
	case !readable:
	case t.celsius >= float64(g.limits.StopC):
		g.begin(ModePaused, t)
	case t.celsius >= float64(g.limits.HoldC) && g.mode != ModePaused:
		g.begin(ModeHold, t)
	}
	if g.mode == "" {
		return
	}
	if readable && t.celsius >= float64(g.limits.HoldC-heatResumeMargin) {
		g.coolSince = time.Time{}
		return
	}
	if g.coolSince.IsZero() {
		g.coolSince = now
	}
	if now.Sub(g.coolSince) >= heatResumeDelay {
		g.mode = ""
	}
}

func (g *heatGuard) begin(mode Mode, reached temperature) {
	if g.mode != mode {
		g.mode, g.reached = mode, reached
	}
}

// apply adds the limits to a decision made from the signals. A closed lid goes before heat, heat that stops work before
// the battery, and heat that only holds comes last.
func (g *heatGuard) apply(d Decision) Decision {
	limit := g.limits.HoldC
	switch {
	case g.mode == ModePaused && (d.Mode != ModePaused || d.Reason == ReasonBattery):
		limit = g.limits.StopC
		d.MayKeepAwake = false
	case g.mode == ModeHold && d.Mode == ModeWork:
	default:
		return d
	}
	d.Mode, d.Reason = g.mode, ReasonHeat
	d.Detail = fmt.Sprintf("heat: %s %d °C, the limit is %d °C; work resumes after %v below %d °C",
		g.reached.sensor, roundUp(g.reached.celsius), limit, heatResumeDelay, g.limits.HoldC-heatResumeMargin)
	return d
}

func roundUp(celsius float64) int { return int(math.Ceil(celsius)) }
