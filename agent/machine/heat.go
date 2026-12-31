// The temperature limits: at which chip temperature the agent takes no new job, slows down and stops what runs, and works
// again.
package machine

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

// Owner decision 2026-12-31: from 95 °C (raised from 90, which this Mac reaches in ordinary work) no new job until it is
// below 95 °C again; from 105 °C slow the jobs down first.
// The chip's own control holds this Mac near 99 °C under a long full load.
const (
	defaultHeatHoldC = 95
	defaultHeatStopC = 105
	heatResumeMargin = 0
	heatResumeDelay  = time.Minute
	// throttleLimit is how long throttled jobs may leave the chip at the stop limit before they are stopped.
	throttleLimit = time.Minute
)

const (
	// EnvHeatHold and EnvHeatStop move the two limits, in °C. No value turns them off.
	EnvHeatHold = "CI_SCOPE_HEAT_HOLD_C"
	EnvHeatStop = "CI_SCOPE_HEAT_STOP_C"

	lowestHeatLimit  = 40
	highestHeatLimit = 110
)

// HeatLimits are the chip temperatures in °C from which the agent takes no new job (HoldC) and throttles what runs, and
// stops it when that does not help (StopC).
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
	// throttle: the jobs are slowed down.
	throttle bool
	// hotSince is the first of the samples in a row at or above StopC; zero after one below it.
	hotSince time.Time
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
		g.tooHot(t, now)
	default:
		g.hotSince = time.Time{}
		if t.celsius >= float64(g.limits.HoldC) && g.mode == "" {
			g.mode, g.reached = ModeHold, t
		}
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
		*g = heatGuard{limits: g.limits}
	}
}

// tooHot throttles first, and stops the jobs when every temperature that was read during throttleLimit was at the stop
// limit all the same. A read that failed is left out: it is neither at the limit nor below it.
func (g *heatGuard) tooHot(t temperature, now time.Time) {
	if g.hotSince.IsZero() {
		g.hotSince = now
	}
	switch {
	case g.mode == ModePaused:
	case !g.throttle:
		g.mode, g.throttle, g.reached = ModeHold, true, t
	case now.Sub(g.hotSince) >= throttleLimit:
		g.mode, g.throttle, g.reached = ModePaused, false, t
	}
}

// apply adds the limits to a decision made from the signals. A closed lid goes before heat, heat that stops work before
// the battery, and heat that only holds comes last.
func (g *heatGuard) apply(d Decision) Decision {
	state, limit := "", fmt.Sprintf("the limit is %d °C", g.limits.HoldC)
	switch {
	case g.mode == ModePaused && (d.Mode != ModePaused || d.Reason == ReasonBattery):
		limit = fmt.Sprintf("not below %d °C after %v of throttling", g.limits.StopC, throttleLimit)
		d.MayKeepAwake = false
	case g.throttle && d.Mode != ModePaused:
		state, limit = "throttled, ", fmt.Sprintf("the limit is %d °C", g.limits.StopC)
		d.Throttle = true
	case g.mode == ModeHold && d.Mode == ModeWork:
	default:
		return d
	}
	d.Mode, d.Reason = g.mode, ReasonHeat
	d.Detail = fmt.Sprintf("heat: %s%s %d °C, %s; work resumes after %v below %d °C",
		state, g.reached.sensor, roundUp(g.reached.celsius), limit, heatResumeDelay, g.limits.HoldC-heatResumeMargin)
	return d
}

func roundUp(celsius float64) int { return int(math.Ceil(celsius)) }
