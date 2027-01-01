// The temperature limits: at which chip temperature the agent takes no new job, slows down and stops what runs, and works
// again.
package machine

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

// The one temperature that is judged, shown and reported is the smoothed T: every sensorEvery it moves by 1 − e^(−Δt/smoothingTime)
// of its distance to the hottest sensor of the chip. That one alone jumps by up to 9 °C in 5 s when load moves to another core.
const (
	sensorEvery   = 2 * time.Second
	smoothingTime = 10 * time.Second
	// smoothingGap: after a longer time without a reading T starts again from the next one.
	smoothingGap = 30 * time.Second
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

// A shown temperature is rounded to the nearest value, but never up to a limit that the exact one has not reached: "95 °C"
// beside a limit of 95 °C means that the limit counts.

func (l HeatLimits) shownDegrees(celsius float64) int {
	return int(l.keepBelow(celsius, float64(wholeDegrees(celsius)), 1))
}

func (l HeatLimits) shownTenths(celsius float64) float64 {
	return tenths(l.keepBelow(celsius, tenths(celsius), 0.1))
}

func (l HeatLimits) keepBelow(exact, rounded, step float64) float64 {
	for _, limit := range []float64{float64(l.HoldC), float64(l.StopC)} {
		if exact < limit && rounded >= limit {
			return limit - step
		}
	}
	return rounded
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

// smoother keeps T.
type smoother struct {
	celsius float64
	// at and moment are those of the last reading that counted; at is zero before the first.
	at     time.Time
	moment Moment
}

// take moves T to a reading, or starts it there when the one before is too old or the Mac slept since.
func (s *smoother) take(t temperature) float64 {
	passed := t.at.Sub(s.at)
	if s.at.IsZero() || passed > smoothingGap || sleptBetween(s.moment, t.moment) > sleptLimit {
		s.celsius = t.celsius
	} else {
		s.celsius += (1 - math.Exp(-passed.Seconds()/smoothingTime.Seconds())) * (t.celsius - s.celsius)
	}
	s.at, s.moment = t.at, t.moment
	return s.celsius
}

// HeatState is what the state file tells about the heat beside the temperature itself.
type HeatState struct {
	// RawC is the hottest sensor in °C, not smoothed; for diagnosis only.
	RawC float64
	// SampledAt is when the temperature was read; zero, like RawC, when it could not be.
	SampledAt time.Time
	Limits    HeatLimits
	// Since is when the hold, throttle or pause for heat began, and StartedC the temperature then. StartedC is 0 when
	// the system's thermal level alone decides; both are zero without a stop for heat.
	Since    time.Time
	StartedC float64
}

// heatGuard remembers that a limit was reached until the chip has been cool for heatResumeDelay, so a temperature that
// swings around a limit does not start and stop work.
type heatGuard struct {
	limits HeatLimits
	// mode is ModeHold or ModePaused after a limit was reached, else "".
	mode Mode
	// startedC is the temperature that began the present hold, throttle or pause, at since.
	startedC float64
	since    time.Time
	// nowC is the last temperature; 0 when it could not be read.
	nowC float64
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
	g.nowC = t.celsius
	switch {
	case !readable:
	case t.celsius >= float64(g.limits.StopC):
		g.tooHot(t, now)
	default:
		g.hotSince = time.Time{}
		if t.celsius >= float64(g.limits.HoldC) && g.mode == "" {
			g.mode, g.startedC, g.since = ModeHold, t.celsius, now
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
		g.mode, g.throttle, g.startedC, g.since = ModeHold, true, t.celsius, now
	case now.Sub(g.hotSince) >= throttleLimit:
		g.mode, g.throttle, g.startedC, g.since = ModePaused, false, t.celsius, now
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
	current := ""
	if g.nowC > 0 {
		current = fmt.Sprintf(", now %d °C", g.limits.shownDegrees(g.nowC))
	}
	d.Detail = fmt.Sprintf("heat: %sstarted at %d °C%s, %s; work resumes after %v below %d °C",
		state, g.limits.shownDegrees(g.startedC), current, limit, heatResumeDelay, g.limits.HoldC-heatResumeMargin)
	return d
}

func wholeDegrees(celsius float64) int { return int(math.Round(celsius)) }

func tenths(celsius float64) float64 { return math.Round(celsius*10) / 10 }
