// Tests the background band with a real tree of processes.
package agent

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// breeder starts a child every 50 ms, every fourth one through a parent that ends at once. $0 marks them all. It ends
// by itself in case the test cannot end it.
const breeder = `while [ $SECONDS -lt 1800 ]; do
	for i in 1 2 3; do (exec -a "$0" sleep 1800) & sleep 0.05; done
	( (exec -a "$0" sleep 1800) & ); sleep 0.05
done`

// marked gives the priority of each process that has the marker as its name, by pid.
func marked(t *testing.T, marker string) map[int]int {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-axww", "-o", "pid=,pri=,args=").Output()
	if err != nil {
		t.Fatal(err)
	}
	found := map[int]int{}
	for line := range strings.Lines(string(out)) {
		if fields := strings.Fields(line); len(fields) == 4 && fields[2] == marker {
			pid, _ := strconv.Atoi(fields[0])
			found[pid], _ = strconv.Atoi(fields[1])
		}
	}
	return found
}

func inBand(priorities map[int]int) (n int) {
	for _, priority := range priorities {
		if priority == bandPriority {
			n++
		}
	}
	return n
}

// The agent looks every 250 ms, so a few children are always born after its last look.
func TestNoRealDescendantStaysInTheBand(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "bred")
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	defer job.end()
	command := exec.CommandContext(job.ctx, "/bin/bash", "-c", breeder, marker)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Only the shell is killed at its end: its children live on.
	started, ended := stopOnPause(job.ctx, command, func() error { return command.Process.Kill() })
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	started()
	end := sync.OnceFunc(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		ended()
	})
	defer func() {
		end()
		for pid := range marked(t, marker) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	if priorityOf(t, syscall.Getpid()) == bandPriority {
		t.Log("the tests run in the background band themselves: nothing to see")
		return
	}
	throttle := func(on bool) {
		pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeHold, Reason: machine.ReasonHeat, Throttle: on})
	}
	for _, step := range []struct {
		name string
		lift func()
	}{{"the Mac is cool", func() { throttle(false) }}, {"the command has ended", end}} {
		throttle(true)
		before := len(marked(t, marker))
		for deadline := time.Now().Add(treeLimit); ; time.Sleep(100 * time.Millisecond) {
			if now := marked(t, marker); len(now) >= before+20 && inBand(now) >= 20 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the throttle does not reach the children")
			}
		}
		step.lift()
		time.Sleep(3 * time.Second)
		if all := marked(t, marker); inBand(all) != 0 || len(all) < 20 {
			t.Errorf("%s: %d of %d processes are still in the band", step.name, inBand(all), len(all))
		}
	}
}

func TestTakingAProcessOutLeavesABandOfItsOwn(t *testing.T) {
	start := func(name string, args ...string) int {
		command := exec.Command(name, args...)
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
		return command.Process.Pid
	}
	own, plain := start("/usr/sbin/taskpolicy", "-b", "/bin/sleep", "1800"), start("/bin/sleep", "1800")
	for deadline := time.Now().Add(treeLimit); priorityOf(t, own) != bandPriority; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("taskpolicy did not begin")
		}
	}
	before := priorityOf(t, plain)
	for _, on := range []bool{false, true, false} {
		if err := errors.Join(setBackground(own, on), setBackground(plain, on)); err != nil {
			t.Fatal(err)
		}
		want := before
		if on {
			want = bandPriority
		}
		if got := priorityOf(t, plain); got != want || priorityOf(t, own) != bandPriority {
			t.Errorf("band %v: the plain process has priority %d, want %d; the other one %d", on, got, want, priorityOf(t, own))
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
