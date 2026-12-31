//go:build darwin && cgo

// Reads the real sensors. macOS does not promise them: where they are missing, the read must say so.
package machine

import (
	"syscall"
	"testing"
	"time"
)

func processorTime(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func TestTheRealSensorsAreReadOrReportedMissing(t *testing.T) {
	const reads = 20
	var sensors []Sensor
	var err error
	begin, used := time.Now(), processorTime(t)
	for range reads {
		sensors, err = macSource{}.Sensors()
	}
	took, used := time.Since(begin)/reads, (processorTime(t)-used)/reads
	got := hottest(sensors, err)
	if got.err != nil {
		if len(sensors) != 0 && err != nil {
			t.Fatalf("%d sensors and the error %v", len(sensors), err)
		}
		t.Logf("temperature unavailable: %v", got.err)
		return
	}
	t.Logf("%d sensors, hottest %.2f °C, one read %v, processor time %v", len(sensors), got.celsius, took, used)
	if len(sensors) == 0 || got.celsius < 20 || got.celsius > 110 {
		t.Fatalf("%d sensors, hottest %+v", len(sensors), got)
	}
	named := 0
	for _, s := range sensors {
		if s.Name != "" {
			named++
		}
	}
	if named == 0 {
		t.Error("no sensor has a name")
	}
}

func TestAMacOSWithoutTheFunctionsGivesAnError(t *testing.T) {
	sensors, err := readSensors("Missing")
	if err == nil || len(sensors) != 0 {
		t.Fatalf("%d sensors, %v", len(sensors), err)
	}
}

func TestTheRealSourceHasSensors(t *testing.T) {
	if _, ok := NewSource().(Thermometer); !ok {
		t.Fatal("the source of this Mac has no sensors")
	}
}
