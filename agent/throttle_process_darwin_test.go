// Tests the background band with a real tree of processes.
package agent

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// bandPriority is the scheduling priority of every process in the background band.
const bandPriority = 4

// priorityOf asks ps; -1 when the process has ended. getpriority(PRIO_DARWIN_PROCESS) answers 0 for another process that is in the band.
func priorityOf(t *testing.T, pid int) int {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-o", "pri=", "-p", strconv.Itoa(pid)).Output()
	if _, ended := errors.AsType[*exec.ExitError](err); ended {
		return -1
	}
	if err != nil {
		t.Fatal(err)
	}
	priority, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return priority
}

func TestTheThrottleMovesARealTreeIntoTheBandAndBack(t *testing.T) {
	dir := t.TempDir()
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	defer job.end()
	ctx, cancel := context.WithCancel(job.ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = treeRunner{dir, "gate"}.Run(ctx, LocalGateJob{})
	}()
	rows := treeRows(t, dir, "gate")
	defer func() {
		cancel()
		<-ended
		for _, row := range rows {
			if row.alive(t) {
				_ = syscall.Kill(row.pid, syscall.SIGKILL)
			}
		}
	}()
	// 4 already when the tests themselves run in the background.
	before := priorityOf(t, rows[0].pid)
	for _, step := range []struct {
		throttle bool
		want     int
	}{{true, bandPriority}, {false, before}, {true, bandPriority}} {
		pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeHold, Reason: machine.ReasonHeat, Throttle: step.throttle})
		for i, row := range rows {
			for deadline := time.Now().Add(treeLimit); priorityOf(t, row.pid) != step.want; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("throttle %v: process %d has priority %d, want %d", step.throttle, i, priorityOf(t, row.pid), step.want)
				}
			}
		}
	}
	if own := priorityOf(t, syscall.Getpid()); own == bandPriority && before != bandPriority {
		t.Error("the agent itself is in the band")
	}
	// The command ends while the Mac is still throttled; what is left of its tree is not.
	cancel()
	<-ended
	for i, row := range rows {
		// It may be ending just now.
		if priority := priorityOf(t, row.pid); priority != before && row.alive(t) {
			t.Errorf("process %d outlives the command with priority %d, want %d", i, priority, before)
		}
	}
}

func TestOnlyOwnProcessesCanBeMoved(t *testing.T) {
	if setBackground(1, true) == nil || setBackground(1<<30, true) == nil {
		t.Fatal("launchd or a missing process was moved")
	}
}

func BenchmarkProcessTable(b *testing.B) {
	for b.Loop() {
		if _, err := processTable(); err != nil {
			b.Fatal(err)
		}
	}
}
