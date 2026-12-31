// The settings of the machine state: the battery minimum, the heat limits and where the state file goes.
package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const (
	// EnvBatteryMin is the charge at which work on battery stops.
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
	// Heat holds the temperature limits; NewTracker takes the defaults for invalid ones.
	Heat HeatLimits
	// StateFile is where the state is written for the app; empty writes none.
	StateFile string
}

// Load reads all settings from the environment.
func Load(getenv func(string) string) (Settings, error) {
	settings, err := LoadSettings(getenv)
	if err != nil {
		return Settings{}, err
	}
	settings.Heat, err = loadHeatLimits(getenv)
	if err != nil {
		return Settings{}, err
	}
	return settings, nil
}

// LoadSettings reads the settings without the heat limits.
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
