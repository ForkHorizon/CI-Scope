// Tests that the started agent hears of the Mac's sleep and takes no job until it is fully awake again.
package main

import (
	"context"
	"io"
	"log"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/machine"
)

// steeredMac is a steeredSource with the sleep notices of a Mac.
type steeredMac struct {
	steeredSource
	wake  machine.Wake
	sleep func(context.Context)
	woke  func()
}

func (m *steeredMac) Wake() machine.Wake    { return m.wake }
func (m *steeredMac) NewHold() machine.Hold { return noHold{} }
func (m *steeredMac) FollowSleep(ctx context.Context, sleep func(context.Context), woke func()) error {
	m.sleep, m.woke = sleep, woke
	<-ctx.Done()
	return nil
}

type noHold struct{}

func (noHold) Take() error    { return nil }
func (noHold) Release() error { return nil }

func TestTheStartedAgentTakesNoJobBetweenASleepNoticeAndAFullWake(t *testing.T) {
	open := machine.Signals{Lid: machine.LidOpen, Power: machine.PowerAC, BatteryPercent: 80, ExternalDisplay: machine.DisplayNo, Thermal: machine.ThermalNominal}
	useMachine(t, open)
	synctest.Test(t, func(t *testing.T) {
		log.SetOutput(io.Discard)
		mac := &steeredMac{steeredSource: make(steeredSource), wake: machine.WakeFull}
		newSource = func() machine.Source { return mac }
		// The empty client has no identity: a call fails before any network.
		stop, err := startLocalGateWorker(t.Context(), &agent.SchedulerServerClient{})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		check := func(when string, want bool) {
			t.Helper()
			mac.steeredSource <- open
			synctest.Wait()
			if may, why := machineTracker.MayClaim(t.Context()); may != want {
				t.Errorf("%s: may claim = %v (%s)", when, may, why)
			}
		}
		check("awake", true)
		mac.sleep(t.Context())
		check("after the notice", false)
		mac.wake = machine.WakeDark
		check("in a background wake", false)
		mac.wake = machine.WakeFull
		time.Sleep(time.Second)
		mac.woke()
		check("after the wake", true)
	})
}

func TestTheRealSourceComesWithItsMac(t *testing.T) {
	if _, ok := machine.NewSource().(machine.Mac); ok != realMac {
		t.Fatalf("the source is a Mac: %v, want %v", ok, realMac)
	}
}
