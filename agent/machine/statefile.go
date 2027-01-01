// Writes machine-state.json, from which the app and a person read what the agent decided.
package machine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"
)

// The file is written at every temperature. Without sensors it is refreshed this often: a reader takes a file older than
// 45 s for a stopped agent.
const stateFileEvery = 10 * time.Second

// stateFile is the shape fixed in 00-CONTRACT.md, "Agent machine state file".
type stateFile struct {
	Version         int     `json:"version"`
	UpdatedAt       int64   `json:"updatedAt"`
	Since           int64   `json:"since"`
	Mode            Mode    `json:"mode"`
	Reason          Reason  `json:"reason"`
	Detail          string  `json:"detail"`
	Lid             Lid     `json:"lid"`
	Power           Power   `json:"power"`
	BatteryPercent  *int    `json:"batteryPercent"`
	ExternalDisplay *bool   `json:"externalDisplay"`
	ThermalLevel    Thermal `json:"thermalLevel"`
	// HottestC stays a whole number: the apps before SmoothedC refuse the whole file when it has a fraction.
	HottestC          *int   `json:"hottestC"`
	Sensors           string `json:"sensors"`
	KeepAwake         bool   `json:"keepAwake"`
	BatteryMinPercent int    `json:"batteryMinPercent"`
	// The fields below are left out when there is nothing to tell.
	SmoothedC    float64 `json:"smoothedC,omitempty"`
	RawHottestC  float64 `json:"rawHottestC,omitempty"`
	SampledAt    int64   `json:"sampledAt,omitempty"`
	HeatHoldC    int     `json:"heatHoldC,omitempty"`
	HeatStopC    int     `json:"heatStopC,omitempty"`
	HeatSince    int64   `json:"heatSince,omitempty"`
	HeatStartedC float64 `json:"heatStartedC,omitempty"`
}

// Encode gives the state as one line of JSON in the shape of the state file.
func (s State) Encode(batteryMinPercent int, now time.Time) ([]byte, error) {
	file := stateFile{
		Version: 1, UpdatedAt: now.UnixMilli(), Since: s.Since.UnixMilli(),
		Mode: s.Decision.Mode, Reason: s.Decision.Reason, Detail: s.Decision.Detail,
		Lid: s.Signals.Lid, Power: s.Signals.Power, ThermalLevel: s.Signals.Thermal,
		Sensors: "unavailable", KeepAwake: s.KeepAwake, BatteryMinPercent: batteryMinPercent,
		SmoothedC: s.Heat.Limits.shownTenths(s.HottestC), RawHottestC: tenths(s.Heat.RawC), SampledAt: unixMilli(s.Heat.SampledAt),
		HeatHoldC: s.Heat.Limits.HoldC, HeatStopC: s.Heat.Limits.StopC,
		HeatSince: unixMilli(s.Heat.Since), HeatStartedC: s.Heat.Limits.shownTenths(s.Heat.StartedC),
	}
	if s.HottestC > 0 {
		hottest := s.Heat.Limits.shownDegrees(s.HottestC)
		file.HottestC, file.Sensors = &hottest, "ok"
	}
	if percentKnown(s.Signals) {
		file.BatteryPercent = &s.Signals.BatteryPercent
	}
	if external := s.Signals.ExternalDisplay == DisplayYes; external || s.Signals.ExternalDisplay == DisplayNo {
		file.ExternalDisplay = &external
	}
	return json.Marshal(file)
}

func unixMilli(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// writeStateFile runs beside the tracker, so a slow disk never delays a decision.
func (t *Tracker) writeStateFile(ctx context.Context, kick <-chan struct{}) {
	ticker := time.NewTicker(stateFileEvery)
	defer ticker.Stop()
	logged := map[string]bool{}
	for {
		state, _ := t.Watch()
		data, err := state.Encode(t.settings.BatteryMinPercent, time.Now())
		if err == nil {
			err = replaceFile(t.settings.StateFile, append(data, '\n'))
		}
		if kind := errorKind(err); err != nil && !logged[kind] {
			logged[kind] = true
			log.Printf("agent: the machine state file is not written: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-ticker.C:
		}
		ticker.Reset(stateFileEvery)
	}
}

// errorKind drops the file name, which is a new one at every attempt.
func errorKind(err error) string {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}
	if linkErr, ok := errors.AsType[*os.LinkError](err); ok {
		return linkErr.Op + ": " + linkErr.Err.Error()
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// replaceFile writes data so that a reader sees the old file or the new one, never a part. CreateTemp gives mode 0600.
func replaceFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		err = errors.Join(err, os.Remove(file.Name()))
	}
	return err
}
