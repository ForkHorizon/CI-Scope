// Tests the state file: its shape, mode and refresh, and that a reader never sees a part of it.
package machine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func readState(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("%v in %q", err, data)
	}
	return state
}

func TestTheStateFileHasTheShapeOfTheContract(t *testing.T) {
	since, now := time.UnixMilli(1000), time.UnixMilli(2000)
	known := State{Signals: inTheBag, Decision: Decide(inTheBag, 35, false), Since: since}
	unknown := State{Signals: Unknown(), Decision: Decide(Unknown(), 35, false), Since: since}
	for name, row := range map[string]struct {
		state State
		want  map[string]any
	}{
		"known":   {known, map[string]any{"lid": "closed", "power": "battery", "batteryPercent": 90.0, "externalDisplay": false, "thermalLevel": "nominal"}},
		"unknown": {unknown, map[string]any{"lid": "unknown", "power": "unknown", "batteryPercent": nil, "externalDisplay": nil, "thermalLevel": "unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := row.state.Encode(35, now)
			if err != nil || strings.Contains(string(data), "\n") {
				t.Fatalf("%q, %v", data, err)
			}
			for key, value := range map[string]any{"version": 1.0, "updatedAt": 2000.0, "since": 1000.0, "mode": "paused", "reason": "lid-closed",
				"detail": row.state.Decision.Detail, "hottestC": nil, "sensors": "unavailable", "keepAwake": false, "batteryMinPercent": 35.0} {
				row.want[key] = value
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, row.want) {
				t.Fatalf("got  %v\nwant %v (%v)", got, row.want, err)
			}
		})
	}
	desk := State{Signals: atDesk, Decision: Decide(atDesk, 30, false)}
	if data, _ := desk.Encode(30, now); !strings.Contains(string(data), `"externalDisplay":true`) || !strings.Contains(string(data), `"reason":""`) {
		t.Fatalf("at a desk: %s", data)
	}
}

func TestTheStateFileFollowsChangesAndIsRefreshed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "made", "by the agent")
	path := filepath.Join(root, stateFileName)
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30, StateFile: path})
		synctest.Wait()
		if state := readState(t, path); state["mode"] != "paused" {
			t.Fatalf("before the first reading: %v", state)
		}
		f.deliver(atHome)
		first := readState(t, path)
		if first["mode"] != "work" || first["updatedAt"] != float64(time.Now().UnixMilli()) {
			t.Fatalf("after a reading: %v", first)
		}
		charge := atHome
		charge.BatteryPercent = 77
		f.deliver(charge)
		if state := readState(t, path); state["batteryPercent"] != 77.0 {
			t.Fatalf("after another charge: %v", state)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if later := readState(t, path); later["updatedAt"].(float64) < first["updatedAt"].(float64)+1 || later["since"] != first["since"] {
			t.Fatalf("15 s later: %v, first %v", later, first)
		}
	})
	for name, want := range map[string]os.FileMode{path: 0o600, root: 0o700} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %v", name, info.Mode(), err, want)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Errorf("left in the folder: %v, %v", entries, err)
	}
}

func TestAFailedWriteIsLoggedOncePerKindAndChangesNoDecision(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30, StateFile: filepath.Join(blocked, stateFileName)})
		synctest.Wait()
		for range 5 {
			f.deliver(atHome)
			time.Sleep(stateFileEvery)
		}
		f.want(t, ModeWork, ReasonNone, "")
		f.wantLog(t, "state file is not written", "may work")
	})
}

func TestAnUnwritableTargetLeavesNoTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, stateFileName)
	// A folder in the place of the file: the write works, the rename fails, every time under a new temporary name.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	first, second := replaceFile(path, []byte("x")), replaceFile(path, []byte("x"))
	if first == nil || second == nil || errorKind(first) != errorKind(second) {
		t.Fatalf("errors %v and %v; want two of one kind", first, second)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("left in the folder: %v, %v", entries, err)
	}
}

func TestAReaderNeverSeesAPartOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	texts := []string{strings.Repeat("a", 100_000), strings.Repeat("b", 50_000)}
	if err := replaceFile(path, []byte(texts[0])); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := range 200 {
			if err := replaceFile(path, []byte(texts[i%2])); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		data, err := os.ReadFile(path)
		if err != nil || (string(data) != texts[0] && string(data) != texts[1]) {
			t.Fatalf("read %d bytes, %v", len(data), err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}

// Replays the steps of the task's simulation; `go test -run Replay -v` prints the decision and the file at each step.
func TestReplayOfAnEveningWithTheMac(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateFileName)
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30, StateFile: path})
		for _, step := range []struct {
			name    string
			signals Signals
			mode    Mode
			reason  Reason
		}{
			{"open, AC", atHome, ModeWork, ReasonNone},
			{"closed, battery", inTheBag, ModePaused, ReasonLidClosed},
			{"closed, AC, display", atDesk, ModeWork, ReasonNone},
			{"closed, AC, no display", reading(LidClosed, PowerAC, 90, DisplayNo, ThermalNominal), ModePaused, ReasonLidClosed},
			{"open, battery 25 %", batteryRun(25)[0], ModePaused, ReasonBattery},
			{"open, AC again", atHome, ModeWork, ReasonNone},
			{"critical", reading(LidOpen, PowerAC, 90, DisplayNo, ThermalCritical), ModePaused, ReasonHeat},
			{"nominal", atHome, ModeWork, ReasonNone},
		} {
			f.deliver(step.signals)
			f.want(t, step.mode, step.reason, "")
			state := readState(t, path)
			if state["mode"] != string(step.mode) || state["reason"] != string(step.reason) {
				t.Fatalf("%s: file %v", step.name, state)
			}
			t.Logf("%-24s %-6s %-10s %v | lid %v, power %v, %v %%, display %v, %v", step.name, step.mode, step.reason, state["detail"],
				state["lid"], state["power"], state["batteryPercent"], state["externalDisplay"], state["thermalLevel"])
		}
	})
}
