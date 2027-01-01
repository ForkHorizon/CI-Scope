// Tests that the started agent reads the heat settings and reports the heat of a job.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/machine"
	"github.com/forkhorizon/ci-scope/agent/protocol"
)

func TestWrongHeatSettingsStopTheAgentAtItsStart(t *testing.T) {
	useMachine(t, machine.Signals{})
	for name, value := range map[string]string{machine.EnvHeatHold: "off", machine.EnvHeatStop: "111"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			stop, err := startLocalGateWorker(t.Context(), &agent.SchedulerServerClient{})
			if err == nil {
				stop()
			}
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want one naming %s", err, name)
			}
			if may, _ := newMachineCheck()(t.Context()); may {
				t.Fatal("a wrong setting lets the agent claim")
			}
		})
	}
}

// warmMachine is a fixedSource with a sensor.
type warmMachine struct{ fixedSource }

func (warmMachine) Sensors() ([]machine.Sensor, error) {
	return []machine.Sensor{{Name: "PMU tdie1", Celsius: 62.3}}, nil
}

func TestTheStartedAgentUsesTheHeatSettings(t *testing.T) {
	signals := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal}
	for _, row := range []struct {
		hold, stop string
		mode       machine.Mode
		throttle   bool
	}{{"", "", machine.ModeWork, false}, {"60", "70", machine.ModeHold, false}, {"50", "60", machine.ModeHold, true}} {
		useMachine(t, signals)
		t.Setenv(machine.EnvHeatHold, row.hold)
		t.Setenv(machine.EnvHeatStop, row.stop)
		synctest.Test(t, func(t *testing.T) {
			log.SetOutput(io.Discard)
			newSource = func() machine.Source { return warmMachine{fixedSource{signals}} }
			// The empty client has no identity: a call fails before any network.
			stop, err := startLocalGateWorker(t.Context(), &agent.SchedulerServerClient{})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			synctest.Wait()
			if state, _ := machineTracker.Watch(); state.Decision.Mode != row.mode || state.Decision.Throttle != row.throttle || state.HottestC != 62.3 {
				t.Errorf("hold %q, stop %q at 62.3 °C: %+v", row.hold, row.stop, state)
			}
		})
	}
}

// oneJobServer gives a job once the temperature is known, and hands its report to the test.
type oneJobServer struct{ reports chan json.RawMessage }

func (s oneJobServer) DoServerRequest(_ context.Context, route string, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	answer := map[string]any{"job": nil}
	switch {
	case strings.HasSuffix(route, "local-gates/claim"):
		if state, _ := machineTracker.Watch(); state.HottestC > 0 {
			answer["job"] = map[string]any{"id": "job-1", "repository": "ForkHorizon/Example", "headSha": strings.Repeat("a", 40), "baseSha": strings.Repeat("b", 40)}
		}
	case strings.HasSuffix(route, "local-gates/complete"):
		var sent struct{ Report json.RawMessage }
		if err := json.Unmarshal(request.Payload, &sent); err != nil {
			return protocol.ServerResponseEnvelope{}, err
		}
		select {
		case s.reports <- sent.Report:
		default:
		}
	}
	payload, err := json.Marshal(answer)
	return protocol.ServerResponseEnvelope{RequestID: request.RequestID, Outcome: "completed", Payload: payload}, err
}

// The gates folder is empty, so the job fails at once without any network; its report still has the heat.
func TestTheStartedAgentReportsTheHeatOfAJob(t *testing.T) {
	signals := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalFair}
	useMachine(t, signals)
	log.SetOutput(io.Discard)
	newSource = func() machine.Source { return warmMachine{fixedSource{signals}} }
	server := oneJobServer{reports: make(chan json.RawMessage, 1)}
	client, err := agent.NewSchedulerServerClient(server, protocol.ServerMachineIdentity{MachineID: "m", BootID: "b", AgentInstanceID: "a", SessionID: "s"},
		protocol.ServerFencingFields{SessionEpoch: 1, FenceToken: "f"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := startLocalGateWorker(t.Context(), client)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case report := <-server.reports:
		if !strings.Contains(string(report), `"thermal":{"maxC":62,"maxLevel":"fair"}`) {
			t.Fatalf("report %s", report)
		}
		t.Logf("%s", report)
	case <-time.After(5 * time.Minute):
		t.Fatal("no report")
	}
}

// slowMachine is a fixedSource whose sensors need a while to answer.
type slowMachine struct {
	fixedSource
	wait    time.Duration
	celsius float64
	// hang, when set, holds the answer until it is closed.
	hang chan struct{}
}

func (m slowMachine) Sensors() ([]machine.Sensor, error) {
	if m.hang != nil {
		<-m.hang
	}
	time.Sleep(m.wait)
	if m.celsius == 0 {
		return nil, errors.New("no sensors")
	}
	return []machine.Sensor{{Name: "PMU tdie3", Celsius: m.celsius}}, nil
}

// routeServer writes down the calls, as the last two parts of the route and the reason; its queues are empty.
type routeServer struct {
	mu    sync.Mutex
	calls []string
}

func (s *routeServer) DoServerRequest(_ context.Context, route string, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	var sent struct{ State, Reason string }
	if err := json.Unmarshal(request.Payload, &sent); err != nil {
		return protocol.ServerResponseEnvelope{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, strings.TrimSpace(path.Base(path.Dir(route))+"/"+path.Base(route)+" "+sent.State+" "+sent.Reason))
	return protocol.ServerResponseEnvelope{RequestID: request.RequestID, Outcome: "completed", Payload: json.RawMessage(`{"job":null}`)}, nil
}

func (s *routeServer) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

func TestAStartingAgentAsksForNoJobBeforeTheTemperatureIsKnown(t *testing.T) {
	signals := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal}
	for name, row := range map[string]struct {
		machine slowMachine
		// known is when the first read has ended.
		known  time.Duration
		reason string
	}{
		"hot, 60 ms":         {slowMachine{wait: 60 * time.Millisecond, celsius: 105}, 60 * time.Millisecond, "paused heat"},
		"hot, 3 s":           {slowMachine{wait: 3 * time.Second, celsius: 105}, 3 * time.Second, "paused heat"},
		"above hold, 3 s":    {slowMachine{wait: 3 * time.Second, celsius: 95}, 3 * time.Second, "paused heat"},
		"cool, 3 s":          {slowMachine{wait: 3 * time.Second, celsius: 60}, 3 * time.Second, "ready"},
		"a failed read, 3 s": {slowMachine{wait: 3 * time.Second}, 3 * time.Second, "ready"},
		"a read that hangs":  {slowMachine{hang: make(chan struct{})}, 4 * time.Second, "ready"},
	} {
		t.Run(name, func(t *testing.T) {
			useMachine(t, signals)
			synctest.Test(t, func(t *testing.T) {
				log.SetOutput(io.Discard)
				if row.machine.hang != nil {
					// Of this bubble, so that its fake time goes on.
					row.machine.hang = make(chan struct{})
					defer close(row.machine.hang)
				}
				row.machine.signals = signals
				// Lets a read that runs at the end finish: the time of a bubble stands still after its test.
				defer time.Sleep(row.machine.wait)
				newSource = func() machine.Source { return row.machine }
				server := &routeServer{}
				client, err := agent.NewSchedulerServerClient(server, protocol.ServerMachineIdentity{MachineID: "m", BootID: "b", AgentInstanceID: "a", SessionID: "s"},
					protocol.ServerFencingFields{SessionEpoch: 1, FenceToken: "f"}, 0)
				if err != nil {
					t.Fatal(err)
				}
				stop, err := startLocalGateWorker(t.Context(), client)
				if err != nil {
					t.Fatal(err)
				}
				defer stop()
				time.Sleep(row.known - time.Millisecond)
				synctest.Wait()
				if calls := server.taken(); len(calls) != 0 {
					t.Errorf("before the first read ended: %q", calls)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				calls, claims := server.taken(), 0
				for _, call := range calls {
					if strings.Contains(call, "claim") {
						claims++
					}
				}
				if !slices.Contains(calls, "local-gates/state "+row.reason) || (claims > 0) != (row.reason == "ready") {
					t.Errorf("after the first read: %q", calls)
				}
			})
		})
	}
}
