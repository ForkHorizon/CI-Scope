// The most heat of this machine during a run, for the report of the run.
package agent

import "github.com/forkhorizon/ci-scope/agent/machine"

// LocalGateThermal holds whole numbers only: the server hashes the report's canonical JSON.
type LocalGateThermal struct {
	// MaxC is the highest smoothed chip temperature in °C, to the nearest degree; zero, and then not sent, when none was read.
	MaxC     int             `json:"maxC,omitempty"`
	MaxLevel machine.Thermal `json:"maxLevel"`
}

type heatRecorder interface {
	RecordPeak() (stop func() machine.Peak)
}

// recordHeat follows the heat until stop is called. Without a level there is nothing the server would take.
func (w *LocalGateWorker) recordHeat() (stop func() *LocalGateThermal) {
	if w.Heat == nil {
		return func() *LocalGateThermal { return nil }
	}
	end := w.Heat.RecordPeak()
	return func() *LocalGateThermal {
		peak := end()
		if peak.Level == machine.ThermalUnknown {
			return nil
		}
		return &LocalGateThermal{MaxC: peak.HottestC, MaxLevel: peak.Level}
	}
}
