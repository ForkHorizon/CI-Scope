// Tests that the started agent claims by the machine tracker and stops on a wrong battery minimum.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/machine"
)

type fixedSource struct{ signals machine.Signals }

func (f fixedSource) Run(ctx context.Context, deliver func(machine.Signals)) error {
	f.signals.At = machine.Now()
	deliver(f.signals)
	<-ctx.Done()
	return nil
}

// builtInCheck is the check the program is built with, taken before any test replaces it.
var builtInCheck = newLidCheck

// useMachine gives the agent a machine with these signals and returns its state folder.
func useMachine(t *testing.T, signals machine.Signals) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CI_SCOPE_STATE_ROOT", root)
	t.Setenv(machine.EnvBatteryMin, "")
	t.Setenv(envGateParallel, "1")
	for _, name := range []string{envGatesRoot, envGatesSHA, envGateWorkspace} {
		t.Setenv(name, t.TempDir())
	}
	newLidCheck, newSource, sweepJobTemp = builtInCheck, func() machine.Source { return fixedSource{signals} }, func() {}
	previous := log.Writer()
	t.Cleanup(func() {
		newLidCheck, newSource, sweepJobTemp = builtInCheck, machine.NewSource, agent.SweepJobTemp
		log.SetOutput(previous)
	})
	return root
}

// lineWriter hands every log line to the test.
type lineWriter chan string

func (w lineWriter) Write(line []byte) (int, error) {
	w <- string(line)
	return len(line), nil
}

func TestTheStartedAgentClaimsByTheMachineTracker(t *testing.T) {
	open := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal}
	closed := open
	closed.Lid = machine.LidClosed
	for name, row := range map[string]struct {
		signals machine.Signals
		claims  bool
	}{"open": {open, true}, "closed": {closed, false}} {
		t.Run(name, func(t *testing.T) {
			root := useMachine(t, row.signals)
			// In the fake time of synctest an agent that never claims fails at once.
			synctest.Test(t, func(t *testing.T) {
				lines := make(lineWriter, 1000)
				log.SetOutput(lines)
				// The empty client has no identity: a claim fails before any network, and the loop logs that error.
				stop, err := startLocalGateWorker(t.Context(), &agent.SchedulerServerClient{})
				if err != nil {
					t.Fatal(err)
				}
				limit := time.After(5 * time.Minute)
				decided, claimed := false, false
				for !decided || (row.claims && !claimed) {
					select {
					case line := <-lines:
						decided = decided || strings.Contains(line, "agent: ")
						claimed = claimed || strings.Contains(line, "local gate worker: ")
					case <-limit:
						stop()
						t.Fatalf("decided %v, claimed %v", decided, claimed)
					}
				}
				may, _ := machineTracker.MayClaim(t.Context())
				stop()
				if may != row.claims || claimed != row.claims {
					t.Fatalf("may claim %v, claimed %v; want %v", may, claimed, row.claims)
				}
				data, err := os.ReadFile(filepath.Join(root, "machine-state.json"))
				var state struct{ Mode string }
				if err != nil || json.Unmarshal(data, &state) != nil || state.Mode == "" {
					t.Fatalf("state file %q, %v", data, err)
				}
			})
		})
	}
}

func TestAWrongBatteryMinimumStopsTheAgentAtItsStart(t *testing.T) {
	useMachine(t, machine.Signals{})
	t.Setenv(machine.EnvBatteryMin, "30%")
	stop, err := startLocalGateWorker(t.Context(), &agent.SchedulerServerClient{})
	if err == nil {
		stop()
	}
	if err == nil || !strings.Contains(err.Error(), machine.EnvBatteryMin) {
		t.Fatalf("err = %v, want one naming %s", err, machine.EnvBatteryMin)
	}
	if may, _ := newMachineCheck()(t.Context()); may {
		t.Fatal("a wrong setting lets the agent claim")
	}
}
