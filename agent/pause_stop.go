// Stops a command and every process it started when the Mac pauses, also those in groups and sessions of their own.
package agent

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	// Every process must be gone 2 s after the pause: SIGKILL follows SIGTERM after half of that.
	pauseKillAfter = time.Second
	pauseLookEvery = 25 * time.Millisecond
)

// pauseGiveUpAfter is how long killed processes may take to go before the job is given back without them. A variable so
// that tests on a stalled machine can wait longer.
var pauseGiveUpAfter = 4 * time.Second

// process is a row of the process table. A pid is used again; with its start time it is not.
type process struct {
	pid, parent, group, session int
	started                     int64
	zombie                      bool
}

// processStop is one stop of a tree. Its functions are fields so that tests can stand in for the system.
type processStop struct {
	table func() ([]process, error)
	kill  func(pid int, signal syscall.Signal) error
	// agent is this process: never a target, and the parent of every root.
	agent process
	// The members found so far, by pid, and their groups and sessions.
	known            map[int]process
	groups, sessions map[int]bool
}

func newProcessStop(table func() ([]process, error), kill func(int, syscall.Signal) error, agent process) *processStop {
	return &processStop{table: table, kill: kill, agent: agent, known: map[int]process{}, groups: map[int]bool{}, sessions: map[int]bool{}}
}

// stopProcessTree stops the command root, a child of this process that leads its own group.
func stopProcessTree(root int) (killed, left int) {
	agent := process{pid: syscall.Getpid(), group: syscall.Getpgrp(), session: ownSession()}
	return newProcessStop(processTable, syscall.Kill, agent).stop(root)
}

// stop returns how many processes needed SIGKILL and how many are still there.
func (s *processStop) stop(root int) (killed, left int) {
	started := time.Now()
	// Before any signal: once a parent is gone its children cannot be found through it.
	alive, err := s.look(root)
	// The ci-gates CLI kills the sessions of its check commands itself on SIGTERM.
	if err != nil || len(alive) > 0 && s.groups[root] {
		_ = s.kill(-root, syscall.SIGTERM)
	}
	var firstKill time.Time
	hit := map[process]bool{}
	for ; ; alive, err = s.look(root) {
		if err != nil {
			// Without the table only the group is known, as in stopGroup.
			alive = nil
			if s.kill(-root, 0) == nil {
				alive = []process{{pid: -root}}
			}
		}
		// Counted from the first SIGKILL: a stall of this process must not end the stop before one was sent.
		if len(alive) == 0 || !firstKill.IsZero() && time.Since(firstKill) >= pauseGiveUpAfter {
			return len(hit), len(alive)
		}
		if time.Since(started) >= pauseKillAfter {
			if firstKill.IsZero() {
				firstKill = time.Now()
			}
			for _, p := range alive {
				_ = s.kill(p.pid, syscall.SIGKILL)
				hit[process{pid: p.pid, started: p.started}] = true
			}
		}
		time.Sleep(pauseLookEvery)
	}
}

// look reads the table, adds new members of the tree and gives the members that are alive.
func (s *processStop) look(root int) ([]process, error) {
	rows, err := s.table()
	if err != nil {
		return nil, err
	}
	present := make(map[int]process, len(rows))
	for _, row := range rows {
		present[row.pid] = row
	}
	if row, ok := present[root]; ok && row.parent == s.agent.pid {
		s.add(row)
	}
	// The group outlives a root that has ended already.
	if leader, ok := present[root]; !ok || s.isKnown(leader) {
		s.groups[root] = true
	}
	for added := true; added; {
		added = false
		for _, row := range rows {
			if row.pid != s.agent.pid && !s.isKnown(row) && s.belongs(row, present) {
				s.add(row)
				added = true
			}
		}
	}
	var alive []process
	for _, row := range rows {
		if s.isKnown(row) && !row.zombie {
			alive = append(alive, row)
		}
	}
	return alive, nil
}

func (s *processStop) isKnown(row process) bool {
	known, ok := s.known[row.pid]
	return ok && known.started == row.started
}

func (s *processStop) add(row process) {
	s.known[row.pid] = row
	if row.group != s.agent.group {
		s.groups[row.group] = true
	}
	if row.session != s.agent.session && row.session > 0 {
		s.sessions[row.session] = true
	}
}

// belongs says whether a process is a child of a member or shares a group or session with one. A group or session whose
// leader is there but is no member belongs to somebody else: a pid used again, or a group a member has joined.
func (s *processStop) belongs(row process, present map[int]process) bool {
	if parent, ok := present[row.parent]; ok && s.isKnown(parent) {
		return true
	}
	ours := func(id int, ids map[int]bool) bool {
		leader, ok := present[id]
		return ids[id] && (!ok || s.isKnown(leader))
	}
	return ours(row.group, s.groups) || ours(row.session, s.sessions)
}

// stopOnPause sets command.Cancel: a pause of the job in ctx stops the whole tree of command, any other end of ctx calls
// cancel. The caller calls started after a successful Start, and after Wait ended, which returns once the tree is gone.
func stopOnPause(ctx context.Context, command *exec.Cmd, cancel func() error) (started, ended func()) {
	job := activeJobFrom(ctx)
	if job == nil {
		command.Cancel = cancel
		return func() {}, func() {}
	}
	over, finished := make(chan struct{}), make(chan struct{})
	throttling, endThrottle := context.WithCancel(ctx)
	var throttle sync.WaitGroup
	command.Cancel = func() error {
		select {
		case <-job.stopped:
			return nil // the goroutine of started stops it
		default:
			return cancel()
		}
	}
	started = func() {
		throttle.Go(func() { job.followThrottle(throttling, command.Process.Pid) })
		go func() {
			defer close(finished)
			// Also after another cancel, which gives the command longer than a pause does.
			select {
			case <-job.stopped:
				job.pausedRun().record(stopProcessTree(command.Process.Pid))
			case <-over:
			}
		}()
	}
	return started, func() {
		endThrottle()
		throttle.Wait()
		close(over)
		<-finished
	}
}

// runStoppable runs a command that has its Stdout set, killing it when ctx ends and its whole tree on a pause.
func runStoppable(ctx context.Context, command *exec.Cmd) error {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	started, ended := stopOnPause(ctx, command, func() error { return command.Process.Kill() })
	if err := command.Start(); err != nil {
		return err
	}
	started()
	defer ended()
	return command.Wait()
}

func isPaused(ctx context.Context) bool {
	_, paused := errors.AsType[*pausedRun](context.Cause(ctx))
	return paused
}
