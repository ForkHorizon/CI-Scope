// Reads the two clocks of macOS.
package machine

import (
	"time"

	"golang.org/x/sys/unix"
)

// Now reads both clocks.
func Now() Moment {
	for {
		before, ok1 := readClock(unix.CLOCK_UPTIME_RAW)
		continuous, ok2 := readClock(unix.CLOCK_MONOTONIC_RAW)
		after, ok3 := readClock(unix.CLOCK_UPTIME_RAW)
		if !ok1 || !ok2 || !ok3 {
			return Moment{}
		}
		// A stall between the readings would look like a sleep, or hide one: read again.
		if after-before < sleptLimit/10 {
			return Moment{Continuous: continuous, Awake: before}
		}
	}
}

func readClock(id int32) (time.Duration, bool) {
	var at unix.Timespec
	err := unix.ClockGettime(id, &at)
	return time.Duration(at.Nano()), err == nil
}
