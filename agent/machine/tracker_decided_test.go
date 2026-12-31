// Tests that a watcher can tell the first decision from the stand-in before it.
package machine

import (
	"errors"
	"testing"
	"testing/synctest"
)

func TestTheFirstDecisionIsToldEvenWhenItEqualsTheStandIn(t *testing.T) {
	for name, first := range map[string]func(f *trackerFixture){
		"a closed lid":        func(f *trackerFixture) { f.deliver(inTheBag) },
		"a source that fails": func(f *trackerFixture) { f.source.fail <- errors.New("broken"); synctest.Wait() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := startTracker(t, Settings{BatteryMinPercent: 30})
				synctest.Wait()
				before, changed := f.Watch()
				first(f)
				after, _ := f.Watch()
				if before.Decided || !after.Decided || !isClosed(changed) || after.Decision.Reason != ReasonLidClosed {
					t.Fatalf("before %+v, after %+v, told %v", before, after, isClosed(changed))
				}
			})
		})
	}
}
