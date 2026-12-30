// Tests that a reading from before a sleep never starts work, however short the sleep was.
package machine

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAReadingIsTrustedOnlyWhileTheMacStaysAwake(t *testing.T) {
	read := Moment{Continuous: 10 * time.Hour, Awake: 4 * time.Hour}
	for name, row := range map[string]struct {
		age, awake time.Duration
		why        string
	}{
		"at once":                    {0, 0, ""},
		"awake up to the limit":      {staleAfter, staleAfter, ""},
		"awake beyond the limit":     {staleAfter + time.Second, staleAfter + time.Second, "1m31s old"},
		"a sleep of two seconds":     {3 * time.Second, time.Second, "slept 2s"},
		"a sleep of a minute":        {time.Minute, 0, "slept 1m0s"},
		"a night":                    {8 * time.Hour, time.Second, "slept"},
		"clocks read slightly apart": {time.Second, time.Second - time.Millisecond, ""},
		"a reading from the future":  {-time.Second, -time.Second, "old"},
	} {
		t.Run(name, func(t *testing.T) {
			now := Moment{Continuous: read.Continuous + row.age, Awake: read.Awake + row.awake}
			if why := distrust(read, now); (why == "") != (row.why == "") || !strings.Contains(why, row.why) {
				t.Fatalf("got %q, want %q", why, row.why)
			}
		})
	}
	if distrust(Moment{}, read) == "" || distrust(read, Moment{}) == "" || distrust(Moment{}, Moment{}) == "" {
		t.Fatal("an unknown moment is trusted")
	}
}

func TestAfterAnySleepTheNextClaimWaitsForANewReading(t *testing.T) {
	for _, sleep := range []time.Duration{2 * time.Second, 30 * time.Second, staleAfter - time.Second, 3 * time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			f := startTracker(t, Settings{BatteryMinPercent: 30})
			f.deliver(atHome)
			f.asleep += sleep
			if may, why := f.MayClaim(context.Background()); may || !strings.Contains(why, "slept") {
				t.Errorf("after %v of sleep: may claim = %v (%q)", sleep, may, why)
			}
			f.deliver(atHome)
			f.want(t, ModeWork, ReasonNone, "")
			// Begun before the sleep, delivered after it.
			before := f.clock()
			f.asleep += sleep
			f.deliverRead(atHome, before)
			if may, _ := f.MayClaim(context.Background()); may {
				t.Errorf("a reading begun before %v of sleep lets the agent claim", sleep)
			}
		})
	}
}

func TestAWakeFindsTheLidClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startTracker(t, Settings{BatteryMinPercent: 30})
		f.deliver(atHome)
		f.asleep += 5 * time.Second
		f.deliver(inTheBag)
		f.want(t, ModePaused, ReasonLidClosed, "on battery")
	})
}
