// Reads the chip temperature every few seconds, beside the signals and never in their way.
package machine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	// A read takes about 60 ms. One that takes longer than this counts as failed.
	sensorReadLimit = 4 * time.Second
	// dieSensor begins the name of the sensors on the chip itself, whose maximum counts.
	dieSensor   = "PMU tdie"
	highestReal = 150

	noTemperature = "temperature unavailable"
)

// Sensor is one temperature sensor and its value in °C, which can be garbage.
type Sensor struct {
	Name    string
	Celsius float64
}

// Thermometer is implemented by a source that can also read temperatures. Sensors may fail, hang or give garbage: work
// then depends on the system's thermal level alone.
type Thermometer interface {
	Sensors() ([]Sensor, error)
}

// temperature is the hottest value of one read, or why there is none.
type temperature struct {
	celsius float64
	// at and moment are when the read began.
	at     time.Time
	moment Moment
	// anySensor: there is no sensor on the chip, so every sensor counts.
	anySensor bool
	err       error
}

// hottest leaves out single values that cannot be true (a sensor of this Mac reads -9201). 0 is what macOS gives for no
// value.
func hottest(sensors []Sensor, err error) temperature {
	if err != nil {
		return temperature{err: err}
	}
	if len(sensors) == 0 {
		return temperature{err: errors.New("macOS shows no temperature sensor")}
	}
	t := temperature{anySensor: true}
	for _, s := range sensors {
		if strings.HasPrefix(s.Name, dieSensor) {
			t.anySensor = false
		}
	}
	for _, s := range sensors {
		if (t.anySensor || strings.HasPrefix(s.Name, dieSensor)) && s.Celsius > 0 && s.Celsius <= highestReal {
			if s.Celsius > t.celsius {
				t.celsius = s.Celsius
			}
		}
	}
	if t.celsius == 0 {
		return temperature{err: errors.New("no temperature sensor gives a possible value")}
	}
	return t
}

// followSensors sends a temperature every sensorEvery until ctx ends, also when a read hangs. A read that hangs is never
// joined by a second one, and what it gives in the end is dropped.
func followSensors(ctx context.Context, thermometer Thermometer, clock func() Moment, out chan<- temperature) {
	ticker := time.NewTicker(sensorEvery)
	defer ticker.Stop()
	answer, late := make(chan temperature, 1), false
	for {
		if late {
			select {
			case <-answer:
				late = false
			default:
			}
		}
		got := temperature{err: errors.New("an earlier read still hangs")}
		if !late {
			at, moment := time.Now(), clock()
			go func() {
				t := hottest(thermometer.Sensors())
				t.at, t.moment = at, moment
				answer <- t
			}()
			got, late = await(ctx, answer)
		}
		select {
		case out <- got:
		case <-ctx.Done():
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func await(ctx context.Context, answer <-chan temperature) (got temperature, late bool) {
	limit := time.NewTimer(sensorReadLimit)
	defer limit.Stop()
	select {
	case got = <-answer:
		return got, false
	case <-limit.C:
		return temperature{err: fmt.Errorf("no answer within %v", sensorReadLimit)}, true
	case <-ctx.Done():
		return temperature{err: ctx.Err()}, true
	}
}

// heat is what the tracker keeps of the temperatures.
type heat struct {
	guard  heatGuard
	smooth smoother
	// hottestC is the smoothed temperature; 0 when the last read failed. rawC and sampledAt belong to it.
	hottestC  float64
	rawC      float64
	sampledAt time.Time
	// note goes into the detail of the decision.
	note string
	lost bool
}

func (h *heat) sample(t temperature, now time.Time) {
	h.rawC, h.sampledAt = 0, time.Time{}
	if t.err == nil {
		h.rawC, h.sampledAt = t.celsius, t.at
		t.celsius = h.smooth.take(t)
	}
	h.guard.sample(t, now)
	h.hottestC, h.note = t.celsius, ""
	if t.err != nil {
		h.note = "; " + noTemperature
	} else if t.anySensor {
		h.note = "; no sensor on the chip found, the hottest of all sensors counts"
	}
	if lost := t.err != nil; lost != h.lost {
		h.lost = lost
		if lost {
			log.Printf("agent: %s, the system thermal level alone protects from heat: %v", noTemperature, t.err)
		} else {
			log.Printf("agent: the temperature is read again: %d °C", h.guard.limits.shownDegrees(h.hottestC))
		}
	}
}

// state is for a decision with this reason, made at since.
func (h *heat) state(reason Reason, since time.Time) HeatState {
	s := HeatState{RawC: h.rawC, SampledAt: h.sampledAt, Limits: h.guard.limits}
	if reason == ReasonHeat {
		s.Since = since
		if h.guard.mode != "" {
			s.Since, s.StartedC = h.guard.since, h.guard.startedC
		}
	}
	return s
}

// Peak is the most heat seen over a time.
type Peak struct {
	// HottestC is the highest smoothed temperature in °C, as a shown whole degree; 0 when no temperature could be read.
	HottestC int
	// Level is ThermalUnknown when no level could be read.
	Level Thermal
}

func (p *Peak) add(s State) {
	p.HottestC = max(p.HottestC, s.Heat.Limits.shownDegrees(s.HottestC))
	if thermalRank(s.Signals.Thermal) > thermalRank(p.Level) {
		p.Level = s.Signals.Thermal
	}
}

func thermalRank(level Thermal) int {
	switch level {
	case ThermalNominal:
		return 1
	case ThermalFair:
		return 2
	case ThermalSerious:
		return 3
	case ThermalCritical:
		return 4
	}
	return 0
}

// RecordPeak follows the heat from now on until stop is called, which gives the peak.
func (t *Tracker) RecordPeak() (stop func() Peak) {
	t.mu.Lock()
	defer t.mu.Unlock()
	peak := &Peak{Level: ThermalUnknown}
	peak.add(t.state)
	t.peaks[peak] = struct{}{}
	return func() Peak {
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.peaks, peak)
		return *peak
	}
}
