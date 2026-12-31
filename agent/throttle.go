// Slows down the processes of running jobs while the Mac is too hot, before a pause has to stop them.
package agent

import (
	"context"
	"syscall"
	"time"
)

// throttleEvery is how often new processes are looked for: they start outside the band, and a compiler runs for seconds.
const throttleEvery = 250 * time.Millisecond

// backgroundBand is the tree of one command in the background band. It never signals a process.
type backgroundBand struct {
	tree *processStop
	set  func(pid int, on bool) error
	// in has the start time of each process that was moved.
	in map[int]int64
}

// apply moves the members of the tree that are not in the band yet. One that cannot be moved is tried again next time.
func (b *backgroundBand) apply(root int) {
	alive, err := b.tree.look(root)
	if err != nil {
		return
	}
	for _, p := range alive {
		if started, ok := b.in[p.pid]; (!ok || started != p.started) && b.set(p.pid, true) == nil {
			b.in[p.pid] = p.started
		}
	}
}

// lift takes out every process that was moved and is still the same one.
func (b *backgroundBand) lift() error {
	rows, err := b.tree.table()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if started, ok := b.in[row.pid]; ok && started == row.started {
			_ = b.set(row.pid, false)
		}
	}
	clear(b.in)
	return nil
}

// followThrottle slows down the command root and its tree whenever the Mac is throttled. When ctx ends it takes back what
// it did.
func (j *activeJob) followThrottle(ctx context.Context, root int) {
	p := j.pauser
	if p == nil {
		return
	}
	agent := process{pid: syscall.Getpid(), group: syscall.Getpgrp(), session: ownSession()}
	band := &backgroundBand{tree: newProcessStop(p.table, nil, agent), set: p.setBackground, in: map[int]int64{}}
	throttled := func() bool { return p.throttle }
	for p.until(ctx, throttled) && ctx.Err() == nil {
		began := time.Now()
		for over := false; !over && ctx.Err() == nil; {
			band.apply(root)
			next, cancel := context.WithTimeout(ctx, throttleEvery)
			over = p.until(next, func() bool { return !p.throttle })
			cancel()
		}
		for tries := 0; band.lift() != nil && tries < 3; tries++ {
			time.Sleep(throttleEvery)
		}
		p.mu.Lock()
		j.throttled += time.Since(began)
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
