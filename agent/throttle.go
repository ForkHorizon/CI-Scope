// Slows down the processes of running jobs while the Mac is too hot, before a pause has to stop them.
package agent

import (
	"context"
	"log"
	"slices"
	"syscall"
	"time"
)

const (
	// throttleEvery is how often the tree is looked at. A child inherits the band, but not one that was born before its
	// parent was moved. The looks also learn the groups and sessions by which lift finds a child whose parents have ended.
	throttleEvery = 250 * time.Millisecond
	// Each process is moved this many times in a row, see backgroundBand.
	throttleMoves = 4
	// A sweep ends with the first look that finds nothing new, and after sweepLooks at the latest.
	sweepEvery = 5 * time.Millisecond
	sweepLooks = 20
	// liftSweeps are throttleEvery apart.
	liftSweeps = 3
)

// backgroundBand is the tree of one command in the background band. It never signals a process. A call for a process that
// is in the middle of an exec is lost without an error, so nothing here relies on a single call.
type backgroundBand struct {
	tree *processStop
	set  func(pid int, on bool) error
	// moves counts the moves of each process, by pid and start time.
	moves map[process]int
}

// members gives the live processes of the tree. One that is older than the root is somebody else's: it is never touched.
func (b *backgroundBand) members(root int) ([]process, error) {
	alive, err := b.tree.look(root)
	oldest := b.tree.known[root].started
	return slices.DeleteFunc(alive, func(p process) bool { return p.started < oldest }), err
}

// apply moves the members of the tree. One that cannot be moved is tried again next time.
func (b *backgroundBand) apply(root int) {
	alive, _ := b.members(root)
	for _, p := range alive {
		if key := (process{pid: p.pid, started: p.started}); b.moves[key] < throttleMoves && b.set(p.pid, true) == nil {
			b.moves[key]++
		}
	}
}

// lift takes the tree out again and says whether it reached every process. It is over at once when nobody is left.
func (b *backgroundBand) lift(root int) bool {
	clear(b.moves)
	for range liftSweeps - 1 {
		if found, done := b.sweep(root); done && found == 0 {
			return true
		}
		time.Sleep(throttleEvery)
	}
	_, done := b.sweep(root)
	return done
}

// sweep takes every member out, whether apply saw it or not: a child that was born after the last look inherited the
// band. It looks again until nobody is new, because a parent can still fork before its own turn.
func (b *backgroundBand) sweep(root int) (found int, done bool) {
	cleared := map[int]int64{}
	for range sweepLooks {
		alive, err := b.members(root)
		done = err == nil
		for _, p := range alive {
			if started, ok := cleared[p.pid]; !ok || started != p.started {
				done = false
				_ = b.set(p.pid, false) // fails when it has just ended
				cleared[p.pid] = p.started
			}
		}
		if done {
			break
		}
		time.Sleep(sweepEvery)
	}
	return len(cleared), done
}

// followThrottle slows down the command root and its tree whenever the Mac is throttled. When ctx ends it takes back what
// it did.
func (j *activeJob) followThrottle(ctx context.Context, root int) {
	p := j.pauser
	if p == nil {
		return
	}
	agent := process{pid: syscall.Getpid(), group: syscall.Getpgrp(), session: ownSession()}
	band := &backgroundBand{tree: newProcessStop(p.table, nil, agent), set: p.setBackground, moves: map[process]int{}}
	throttled := func() bool { return p.throttle }
	for p.until(ctx, throttled) && ctx.Err() == nil {
		began := time.Now()
		for over := false; !over && ctx.Err() == nil; {
			band.apply(root)
			next, cancel := context.WithTimeout(ctx, throttleEvery)
			over = p.until(next, func() bool { return !p.throttle })
			cancel()
		}
		throttled := time.Since(began)
		if !band.lift(root) {
			log.Printf("agent: job %s: the end of the throttle did not reach every process, some may stay slow", j.id)
		}
		p.mu.Lock()
		j.throttled += throttled
		p.mu.Unlock()
	}
}

// takeThrottled gives how long the job was throttled and forgets it, so that its end does not log it again.
func (j *activeJob) takeThrottled() time.Duration {
	if j.pauser == nil {
		return 0
	}
	j.pauser.mu.Lock()
	defer j.pauser.mu.Unlock()
	throttled := j.throttled
	j.throttled = 0
	return throttled
}

// wholeSeconds rounds up, so that a short throttle is not told as none.
func wholeSeconds(d time.Duration) int { return int((d + time.Second - 1) / time.Second) }
