// Tests the real clocks as far as an awake Mac allows.
package machine

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTheRealClocksAreTheOnesThatDifferBySleep(t *testing.T) {
	first := Now()
	var boot, uptime unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC_RAW, &boot); err != nil {
		t.Fatal(err)
	}
	if err := unix.ClockGettime(unix.CLOCK_UPTIME_RAW, &uptime); err != nil {
		t.Fatal(err)
	}
	second := Now()
	continuous, awake := time.Duration(boot.Nano()), time.Duration(uptime.Nano())
	if continuous < first.Continuous || continuous > second.Continuous || awake < first.Awake || awake > second.Awake {
		t.Fatalf("%+v, then continuous %v and awake %v, then %+v", first, continuous, awake, second)
	}
	if slept := (second.Continuous - first.Continuous) - (second.Awake - first.Awake); slept.Abs() > sleptLimit {
		t.Fatalf("an awake Mac slept %v", slept)
	}
}
