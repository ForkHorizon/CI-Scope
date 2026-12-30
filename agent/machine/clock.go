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

// distrust says why a reading made at read must not start work at now, or "". A reading from before a sleep, however
// short, says nothing: the lid may have been closed since.
func distrust(read, now Moment) string {
	if read == (Moment{}) || now == (Moment{}) {
		return "the age of the last reading of the signals is not known"
	}
	age, awake := now.Continuous-read.Continuous, now.Awake-read.Awake
	switch {
	case age-awake > sleptLimit:
		return fmt.Sprintf("the Mac slept %v since the last reading of the signals", (age - awake).Round(time.Second))
	case age < 0 || age > staleAfter:
		return fmt.Sprintf("the last reading of the signals is %v old", age.Round(time.Second))
	}
	return ""
}
