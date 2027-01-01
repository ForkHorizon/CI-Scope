// Tests what heat does to a job: the report of a finished one, and the stop, return and resume of a hot Mac.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

type fixedPeak struct {
	peak    machine.Peak
	started int
	stopped int
}

func (f *fixedPeak) RecordPeak() func() machine.Peak {
	f.started++
	return func() machine.Peak { f.stopped++; return f.peak }
}

func TestEveryReportCarriesTheHeatOfItsRun(t *testing.T) {
	for name, row := range map[string]struct {
		peak   machine.Peak
		runner fakeGateRunner
		cancel bool
		want   string
	}{
		"passed":         {machine.Peak{HottestC: 88, Level: machine.ThermalFair}, fakeGateRunner{report: LocalGateReport{Status: "passed"}}, false, `{"maxC":88,"maxLevel":"fair"}`},
		"failed to run":  {machine.Peak{HottestC: 150, Level: machine.ThermalSerious}, fakeGateRunner{err: errors.New("broken")}, false, `{"maxC":150,"maxLevel":"serious"}`},
		"cancelled":      {machine.Peak{HottestC: 60, Level: machine.ThermalNominal}, fakeGateRunner{block: true}, true, `{"maxC":60,"maxLevel":"nominal"}`},
		"no temperature": {machine.Peak{Level: machine.ThermalNominal}, fakeGateRunner{}, false, `{"maxLevel":"nominal"}`},
		"no level":       {machine.Peak{HottestC: 60, Level: machine.ThermalUnknown}, fakeGateRunner{}, false, `null`},
	} {
		t.Run(name, func(t *testing.T) {
			server, heat := &fakeGateServer{job: &LocalGateJob{ID: "job-1"}, cancel: row.cancel}, &fixedPeak{peak: row.peak}
			worker := testGateWorker(server, row.runner)
			worker.Heat = heat
			if _, err := worker.RunOnce(t.Context()); err != nil || len(server.completed) != 1 {
				t.Fatalf("%v, %d reports", err, len(server.completed))
			}
			if got, _ := json.Marshal(server.completed[0].Thermal); string(got) != row.want || heat.started != 1 || heat.stopped != 1 {
				t.Fatalf("thermal %s, want %s; started %d, stopped %d", got, row.want, heat.started, heat.stopped)
			}
		})
	}
	if data, err := json.Marshal(LocalGateReport{}); err != nil || strings.Contains(string(data), "thermal") {
		t.Fatalf("a report without heat sends %s (%v)", data, err)
	}
}

// curveSource is an open lid on AC power with a chip at the temperature the test sets.
type curveSource struct {
	mu      sync.Mutex
	celsius float64
}

func (*curveSource) Run(ctx context.Context, deliver func(machine.Signals)) error {
	for ctx.Err() == nil {
		deliver(machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal, At: machine.Now()})
		pass(ctx, 30*time.Second)
	}
	return nil
}

func (c *curveSource) Sensors() ([]machine.Sensor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return []machine.Sensor{{Name: "PMU tdie1", Celsius: c.celsius}}, nil
}

func (c *curveSource) set(celsius float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.celsius = celsius
}

// Replays the temperature curve of the task; `go test -run HotMac -v` prints what happens.
func TestAHotMacHoldsThenStopsAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := log.Writer()
		log.SetOutput(t.Output())
		defer log.SetOutput(previous)
		source := &curveSource{celsius: 60}
		tracker := machine.NewTracker(source, machine.Settings{BatteryMinPercent: 30, Heat: machine.HeatLimits{HoldC: 95, StopC: 105}})
		server := &pauseTestServer{jobs: []string{"one"}, fail: map[string]error{}, hold: map[string]chan struct{}{}}
		runner := &heldRunner{finish: make(chan struct{})}
		worker := NewLocalGateWorker(server, runner)
		pauser := NewPauser(tracker, server)
		worker.Pause, worker.Heat = pauser, tracker
		ctx, cancel := context.WithCancel(t.Context())
		var loops sync.WaitGroup
		defer loops.Wait()
		defer cancel()
		loops.Go(func() { tracker.Run(ctx) })
		loops.Go(func() { pauser.Run(ctx) })
		for range 2 {
			loops.Go(func() { worker.Loop(ctx) })
		}
		begin := time.Now()
		step := func(celsius float64, d time.Duration) []string {
			source.set(celsius)
			time.Sleep(d)
			synctest.Wait()
			server.mu.Lock()
			defer server.mu.Unlock()
			calls := server.calls
			server.calls = nil
			state, _ := tracker.Watch()
			t.Logf("%4v %5.1f °C  %-6s %-5s %s | %d claims, %d given back", time.Since(begin), celsius, state.Decision.Mode, state.Decision.Reason,
				state.Decision.Detail, count(calls, "claim"), count(calls, "release one heat"))
			return calls
		}
		time.Sleep(time.Second) // off the beat of the sensors
		if calls := step(60, time.Minute); count(calls, "claim") < 2 || len(runner.jobs()) != 1 {
			t.Fatalf("cool: %q, jobs %q", calls, runner.jobs())
		}
		step(99, 30*time.Second)
		server.mu.Lock()
		server.jobs = []string{"two"}
		server.mu.Unlock()
		if calls := step(100, 5*time.Minute); count(calls, "claim") != 0 || count(calls, "heartbeat one") == 0 || runner.count() != 0 {
			t.Fatalf("hold: %q, %d stopped; want no claim and a running job", calls, runner.count())
		}
		if calls := step(110, time.Minute); len(calls) == 0 || count(calls, "release one heat") != 0 || runner.count() != 0 {
			t.Fatalf("throttled: %q, %d stopped; want a running job", calls, runner.count())
		}
		if calls := step(110, 10*time.Second); count(calls, "release one heat") != 1 || runner.count() != 1 {
			t.Fatalf("stop: %q, %d stopped", calls, runner.count())
		}
		// The smoothed temperature needs 5 s to fall below 95 °C: the delay runs from there.
		if calls := step(70, 55*time.Second); count(calls, "claim") != 0 {
			t.Fatalf("before the delay is over: %q", calls)
		}
		if calls := step(70, 65*time.Second); count(calls, "claim") == 0 || !slices.Equal(runner.jobs(), []string{"one", "two"}) {
			t.Fatalf("cool again: %q, jobs %q", calls, runner.jobs())
		}
		close(runner.finish)
		synctest.Wait()
		server.mu.Lock()
		defer server.mu.Unlock()
		if count(server.calls, "complete two passed") != 1 || count(server.calls, "complete one failed") != 0 {
			t.Fatalf("at the end: %q", server.calls)
		}
	})
}
