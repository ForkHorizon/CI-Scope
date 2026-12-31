//go:build darwin && cgo

// Takes the real assertion for moments and follows the real sleep notices, without putting the Mac to sleep.
package machine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const holdRole = "CI_SCOPE_TEST_HOLD"

// holdsOf gives the lines of `pmset -g assertions` about this process.
func holdsOf(t *testing.T, pid int) []string {
	t.Helper()
	var found []string
	for line := range strings.Lines(output(t.Context(), t, "/usr/bin/pmset", "-g", "assertions")) {
		if strings.HasPrefix(strings.TrimSpace(line), fmt.Sprintf("pid %d(", pid)) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found
}

func wantHold(t *testing.T, pid int) {
	t.Helper()
	holds := holdsOf(t, pid)
	if len(holds) != 1 || !strings.Contains(holds[0], ` PreventUserIdleSystemSleep named: "`+HoldName+`"`) {
		t.Fatalf("assertions of the process: %q", holds)
	}
	t.Log(holds[0])
}

func TestTheRealHoldPreventsOnlyIdleSleepAndIsReleased(t *testing.T) {
	hold := NewSource().(Mac).NewHold()
	for range 2 {
		// A second Take or Release changes nothing: one hold is never taken twice.
		for range 2 {
			if err := hold.Take(); err != nil {
				t.Fatal(err)
			}
		}
		wantHold(t, os.Getpid())
		for range 2 {
			if err := hold.Release(); err != nil {
				t.Fatal(err)
			}
		}
		if left := holdsOf(t, os.Getpid()); len(left) != 0 {
			t.Fatalf("left after the release: %q", left)
		}
	}
}

// TestHoldProcess is no test: the one below starts this binary again to have a holder it can kill.
func TestHoldProcess(t *testing.T) {
	if os.Getenv(holdRole) == "" {
		return
	}
	if err := NewSource().(Mac).NewHold().Take(); err != nil {
		t.Fatal(err)
	}
	fmt.Println("taken")
	time.Sleep(sourceLimit)
}

func TestAKilledProcessLeavesNoHold(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestHoldProcess$")
	command.Env = append(os.Environ(), holdRole+"=1")
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Error(err)
	} else {
		wantHold(t, command.Process.Pid)
	}
	_ = command.Process.Kill()
	_ = command.Wait()
	for deadline := time.Now().Add(sourceLimit); ; time.Sleep(50 * time.Millisecond) {
		left := holdsOf(t, command.Process.Pid)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("left after SIGKILL: %q", left)
		}
	}
}

func TestTheRealSleepNoticesStartAndStop(t *testing.T) {
	mac := NewSource().(Mac)
	for wait := range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- mac.FollowSleep(ctx, func(context.Context) {}, func() {}) }()
		// The first stop comes before the wait begins, the others mostly during it.
		time.Sleep(time.Duration(wait) * 20 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(sourceLimit):
			t.Fatal("the notices do not stop")
		}
	}
}

func TestTheRealWakeIsRead(t *testing.T) {
	if wake := NewSource().(Mac).Wake(); wake == WakeUnknown {
		t.Fatal("the system capabilities cannot be read")
	}
}

func TestTheSystemMessagesAreTakenForWhatTheyAre(t *testing.T) {
	// The numbers of IOMessage.h, written out: the constants themselves are what could be mixed up.
	for name, row := range map[string]struct {
		system uint32
		want   int
	}{
		"can sleep":      {0xe0000270, powerCanSleep},
		"will sleep":     {0xe0000280, powerWillSleep},
		"will not sleep": {0xe0000290, 0},
		"has powered on": {0xe0000300, powerWoke},
		"will power on":  {0xe0000320, 0},
		"something else": {0xe0000010, 0},
	} {
		message, kept := received(row.system, 77)
		if message != row.want || row.want != 0 && kept != 77 {
			t.Errorf("%s: message %d with %d, want %d with 77", name, message, kept, row.want)
		}
	}
}
