// Tells how old a reading is, also when the Mac slept in between.
package machine

import (
	"fmt"
	"time"
)

// sleptLimit is more than the two clocks of a Moment can drift apart while the Mac is awake.
const sleptLimit = time.Second

// Moment is a time on two clocks: Continuous runs on while the Mac sleeps, Awake stands still.
type Moment struct {
	Continuous time.Duration
	Awake      time.Duration
}

// sleptBetween is how long the Mac slept; 0 when a moment is not known.
func sleptBetween(from, to Moment) time.Duration {
	if from == (Moment{}) || to == (Moment{}) {
		return 0
	}
	return (to.Continuous - from.Continuous) - (to.Awake - from.Awake)
}

// distrust says why a reading made at read must not start work at now, or "". A reading from before a sleep, however
// short, says nothing: the lid may have been closed since.
func distrust(read, now Moment) string {
	if read == (Moment{}) || now == (Moment{}) {
		return "the age of the last reading of the signals is not known"
	}
	age, slept := now.Continuous-read.Continuous, sleptBetween(read, now)
	switch {
	case slept > sleptLimit:
		return fmt.Sprintf("the Mac slept %v since the last reading of the signals", slept.Round(time.Second))
	case age < 0 || age > staleAfter:
		return fmt.Sprintf("the last reading of the signals is %v old", age.Round(time.Second))
	}
	return ""
}
