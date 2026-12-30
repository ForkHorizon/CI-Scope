// The settings of the machine state: the battery minimum and where the state file goes.
package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const (
	// EnvBatteryMin is the only setting that takes part in a decision.
	EnvBatteryMin = "CI_SCOPE_BATTERY_MIN_PERCENT"
	envStateRoot  = "CI_SCOPE_STATE_ROOT"

	defaultBatteryMin = 30
	lowestBatteryMin  = 5
	highestBatteryMin = 95
	stateFileName     = "machine-state.json"
)

// Settings are fixed for the life of the process.
type Settings struct {
	BatteryMinPercent int
	// StateFile is where the state is written for the app; empty writes none.
	StateFile string
}

// LoadSettings reads the settings from the environment.
func LoadSettings(getenv func(string) string) (Settings, error) {
	settings := Settings{BatteryMinPercent: defaultBatteryMin}
	if value := getenv(EnvBatteryMin); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < lowestBatteryMin || n > highestBatteryMin {
			return Settings{}, fmt.Errorf("%s must be a whole number from %d to %d, not %q", EnvBatteryMin, lowestBatteryMin, highestBatteryMin, value)
		}
		settings.BatteryMinPercent = n
	}
	root := getenv(envStateRoot)
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Settings{}, fmt.Errorf("no folder for the machine state: %w", err)
		}
		root = filepath.Join(home, "Library", "Application Support", "CI-Scope")
	}
	settings.StateFile = filepath.Join(root, stateFileName)
	return settings, nil
}
