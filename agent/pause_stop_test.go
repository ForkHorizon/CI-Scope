// Tests which processes a pause stops and when, on a fake process table in the fake time of testing/synctest.
package agent

import (
	"errors"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

type signalled struct {
	pid    int
	signal syscall.Signal
	after  time.Duration
}

// fakeSystem is a process table whose processes die of SIGKILL, and of SIGTERM unless they are stubborn.
type fakeSystem struct {
	rows     []process
	stubborn map[int]bool
	err      error
	sent     []signalled
	// atTerm changes the table once the group was asked to stop.
	atTerm func(*fakeSystem)
	begin  time.Time
}

func (s *fakeSystem) table() ([]process, error) { return slices.Clone(s.rows), s.err }

func (s *fakeSystem) kill(pid int, signal syscall.Signal) error {
	matches := func(p process) bool { return p.pid == pid || pid < 0 && p.group == -pid }
	if !slices.ContainsFunc(s.rows, matches) {
		return syscall.ESRCH
	}
	if signal == 0 {
		return nil
	}
	s.sent = append(s.sent, signalled{pid, signal, time.Since(s.begin)})
	s.rows = slices.DeleteFunc(s.rows, func(p process) bool {
		return matches(p) && (signal == syscall.SIGKILL || !s.stubborn[p.pid])
	})
	for i, p := range s.rows {
		if !slices.ContainsFunc(s.rows, func(other process) bool { return other.pid == p.parent }) {
			s.rows[i].parent = 1
		}
	}
	if signal == syscall.SIGTERM && s.atTerm != nil {
		s.atTerm(s)
	}
	return nil
}

func (s *fakeSystem) pids() []int {
	var pids []int
	for _, row := range s.rows {
		pids = append(pids, row.pid)
	}
	slices.Sort(pids)
	return pids
}

const agentPID, gatePID = 50, 100

// strangers are never touched: init, the agent, its neighbour and the gate of another job.
func strangers() []process {
	return []process{{pid: 1, group: 1, session: 1, started: 1}, {pid: agentPID, parent: 1, group: 50, session: 40, started: 5},
		{pid: 60, parent: 1, group: 50, session: 40, started: 6}, {pid: 200, parent: agentPID, group: 200, session: 40, started: 20}}
}

func stopFake(t *testing.T, s *fakeSystem) (killed, left int, took time.Duration) {
	t.Helper()
	synctest.Test(t, func(*testing.T) {
		s.begin = time.Now()
		killed, left = newProcessStop(s.table, s.kill, process{pid: agentPID, group: 50, session: 40}).stop(gatePID)
		took = time.Since(s.begin)
	})
	return killed, left, took
}

func TestStopReachesEveryProcessOfTheTree(t *testing.T) {
	gate := process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10}
	for name, row := range map[string]struct {
		tree     []process
		stubborn []int
		killed   int
	}{
		"all heed SIGTERM":        {[]process{gate, {pid: 101, parent: 100, group: 100, session: 40, started: 11}}, nil, 0},
		"the gate ignores it":     {[]process{gate}, []int{100}, 1},
		"sessions of their own":   {[]process{gate, {pid: 101, parent: 100, group: 101, session: 101, started: 11}, {pid: 102, parent: 101, group: 102, session: 101, started: 12}}, nil, 2},
		"an orphan in the group":  {[]process{gate, {pid: 101, parent: 1, group: 100, session: 40, started: 11}}, []int{101}, 1},
		"an orphan in a session":  {[]process{gate, {pid: 101, parent: 100, group: 101, session: 101, started: 11}, {pid: 102, parent: 1, group: 102, session: 101, started: 12}}, nil, 2},
		"the gate has ended":      {[]process{{pid: 101, parent: 1, group: 100, session: 40, started: 11}}, []int{101}, 1},
		"a pid beside its parent": {[]process{{pid: 90, parent: 101, group: 90, session: 90, started: 13}, gate, {pid: 101, parent: 100, group: 101, session: 101, started: 11}}, nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := &fakeSystem{rows: append(strangers(), row.tree...), stubborn: map[int]bool{}}
			for _, pid := range row.stubborn {
				s.stubborn[pid] = true
			}
			killed, left, took := stopFake(t, s)
			if want := []int{1, 50, 60, 200}; !slices.Equal(s.pids(), want) {
				t.Fatalf("left in the table %v, want %v", s.pids(), want)
			}
			if killed != row.killed || left != 0 || took >= 2*time.Second {
				t.Fatalf("killed %d (want %d), left %d, took %v", killed, row.killed, left, took)
			}
			if s.sent[0].pid != -gatePID || s.sent[0].signal != syscall.SIGTERM || s.sent[0].after != 0 {
				t.Fatalf("first signal %+v, want SIGTERM to the gate's group at once", s.sent[0])
			}
			for _, sent := range s.sent[1:] {
				if sent.signal != syscall.SIGKILL || sent.after != pauseKillAfter {
					t.Errorf("signal %+v, want SIGKILL after %v", sent, pauseKillAfter)
				}
			}
		})
	}
}

func TestStopFindsWhatIsStartedAfterTheFirstLook(t *testing.T) {
	s := &fakeSystem{rows: append(strangers(), process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10}), stubborn: map[int]bool{gatePID: true}}
	s.atTerm = func(s *fakeSystem) {
		s.rows = append(s.rows, process{pid: 300, parent: gatePID, group: 300, session: 300, started: 30})
	}
	if killed, left, _ := stopFake(t, s); killed != 2 || left != 0 || len(s.rows) != 4 {
		t.Fatalf("killed %d, left %d, table %v", killed, left, s.pids())
	}
}

func TestAPidUsedAgainIsNotKilled(t *testing.T) {
	gate := process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10}
	child := process{pid: 101, parent: gatePID, group: 101, session: 101, started: 11}
	s := &fakeSystem{rows: append(strangers(), gate, child), stubborn: map[int]bool{}}
	s.atTerm = func(s *fakeSystem) {
		// The child ends; the owner's shell gets its pid, group and session, and has a child of its own. So does the gate's.
		s.rows = append(strangers(), process{pid: 101, parent: 1, group: 101, session: 101, started: 99}, process{pid: 102, parent: 101, group: 101, session: 101, started: 99},
			process{pid: gatePID, parent: 1, group: gatePID, session: 40, started: 99})
	}
	killed, left, _ := stopFake(t, s)
	if killed != 0 || left != 0 || len(s.sent) != 1 || len(s.rows) != 7 {
		t.Fatalf("killed %d, left %d, signals %+v, table %v", killed, left, s.sent, s.pids())
	}
}

func TestAMemberThatJoinedAStrangersGroupDoesNotDragItAlong(t *testing.T) {
	s := &fakeSystem{rows: append(strangers(), process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10},
		process{pid: 101, parent: gatePID, group: 200, session: 40, started: 11}, process{pid: 102, parent: gatePID, group: 50, session: 40, started: 12}), stubborn: map[int]bool{}}
	killed, _, _ := stopFake(t, s)
	if want := []int{1, 50, 60, 200}; killed != 2 || !slices.Equal(s.pids(), want) {
		t.Fatalf("killed %d, table %v, want %v", killed, s.pids(), want)
	}
}

func TestStopDoesNotSignalAGateThatIsGone(t *testing.T) {
	s := &fakeSystem{rows: append(strangers(), process{pid: gatePID, parent: 1, group: gatePID, session: 40, started: 99}), stubborn: map[int]bool{}}
	if killed, left, took := stopFake(t, s); killed != 0 || left != 0 || took != 0 || len(s.sent) != 0 {
		t.Fatalf("killed %d, left %d, took %v, signals %+v", killed, left, took, s.sent)
	}
}

func TestStopWithoutAProcessTableKillsTheGroup(t *testing.T) {
	s := &fakeSystem{err: errors.New("no table"), rows: []process{{pid: gatePID, group: gatePID}}, stubborn: map[int]bool{gatePID: true}}
	_, left, _ := stopFake(t, s)
	if left != 0 || len(s.rows) != 0 || s.sent[0].signal != syscall.SIGTERM || s.sent[1].signal != syscall.SIGKILL || s.sent[1].after != pauseKillAfter {
		t.Fatalf("left %d, signals %+v", left, s.sent)
	}
}

func TestStopGivesUpOnAProcessThatCannotBeKilled(t *testing.T) {
	s := &fakeSystem{rows: append(strangers(), process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10})}
	synctest.Test(t, func(t *testing.T) {
		stop := newProcessStop(s.table, func(int, syscall.Signal) error { return syscall.EPERM }, process{pid: agentPID, group: 50, session: 40})
		if killed, left := stop.stop(gatePID); killed != 1 || left != 1 {
			t.Fatalf("killed %d, left %d; want 1 and 1", killed, left)
		}
	})
}

func TestAStallOfTheAgentDoesNotSkipSIGKILL(t *testing.T) {
	s := &fakeSystem{rows: append(strangers(), process{pid: gatePID, parent: agentPID, group: gatePID, session: 40, started: 10}), stubborn: map[int]bool{gatePID: true}}
	s.atTerm = func(*fakeSystem) { time.Sleep(time.Minute) }
	if killed, left, _ := stopFake(t, s); killed != 1 || left != 0 || len(s.rows) != 4 {
		t.Fatalf("killed %d, left %d, table %v", killed, left, s.pids())
	}
}

func TestAPausedCommandIsStoppedByThePauseAlone(t *testing.T) {
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	defer job.end()
	command := exec.CommandContext(job.ctx, "/bin/sleep", "1800")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cancelled := false
	started, ended := stopOnPause(job.ctx, command, func() error { cancelled = true; return nil })
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	started()
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonHeat})
	err := command.Wait()
	ended()
	if err == nil || cancelled {
		t.Fatalf("err = %v; the slower stop of a cancel ran too: %v", err, cancelled)
	}
}
