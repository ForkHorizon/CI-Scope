// Tests that the battery minimum is the only setting, and that nothing else changes a decision.
package machine

import (
	"path/filepath"
	"strings"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestBatteryMinimumSetting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for value, want := range map[string]int{"": 30, "5": 5, "30": 30, "95": 95} {
		settings, err := LoadSettings(env(map[string]string{EnvBatteryMin: value}))
		if err != nil || settings.BatteryMinPercent != want {
			t.Errorf("%q: got %d, %v; want %d", value, settings.BatteryMinPercent, err, want)
		}
	}
	for _, value := range []string{"4", "96", "0", "-30", "30%", "abc", " 30", "30.5"} {
		if _, err := LoadSettings(env(map[string]string{EnvBatteryMin: value})); err == nil || !strings.Contains(err.Error(), EnvBatteryMin) {
			t.Errorf("%q: err = %v, want one naming %s", value, err, EnvBatteryMin)
		}
	}
}

func TestStateFileLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for root, want := range map[string]string{
		"":       filepath.Join(home, "Library/Application Support/CI-Scope/machine-state.json"),
		"/state": "/state/machine-state.json",
	} {
		if settings, err := LoadSettings(env(map[string]string{envStateRoot: root})); err != nil || settings.StateFile != want {
			t.Errorf("root %q: got %q, %v; want %q", root, settings.StateFile, err, want)
		}
	}
}

func TestNoOtherVariableChangesADecision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	names := []string{"CONTROL_PLANE_URL", "MACHINE_ID", "BOOT_ID", "AGENT_INSTANCE_ID", "CREDENTIAL_ID", "SESSION_REQUEST_ID", "STATE_ROOT",
		"KEYCHAIN_SERVICE", "POOL_IDENTITY", "HEARTBEAT_INTERVAL_MS", "HTTP_TIMEOUT_MS", "GATES_ROOT", "GATES_SHA", "GATE_WORKSPACE",
		"GATE_PARALLEL", "CAPABILITIES", "ALLOW_LID_CLOSED", "IGNORE_LID", "LID", "FORCE_WORK", "THERMAL_MAX", "DISPLAY"}
	for _, value := range []string{"1", "true", "open"} {
		for _, name := range names {
			t.Setenv("CI_SCOPE_"+name, value)
		}
		settings, err := LoadSettings(func(name string) string {
			if name == EnvBatteryMin {
				return ""
			}
			return value
		})
		if err != nil || settings.BatteryMinPercent != 30 {
			t.Fatalf("settings = %+v, err = %v", settings, err)
		}
		eachCombination(func(s Signals, wasLow bool) {
			if rule := broken(s, Decide(s, settings.BatteryMinPercent, wasLow)); rule != "" {
				t.Errorf("every variable set to %q: %+v breaks %q", value, s, rule)
			}
		})
	}
	// The battery minimum itself never opens a closed lid.
	for _, minimum := range []int{lowestBatteryMin, highestBatteryMin} {
		eachCombination(func(s Signals, wasLow bool) {
			desk := s.Power == PowerAC && s.ExternalDisplay == DisplayYes
			if d := Decide(s, minimum, wasLow); s.Lid != LidOpen && !desk && d.Mode != ModePaused {
				t.Errorf("minimum %d: %+v gives %+v", minimum, s, d)
			}
		})
	}
}
