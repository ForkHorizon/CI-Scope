// Keeps the Mac awake while a job runs, and ends the jobs before the Mac sleeps.
package agent

import (
	"context"
	"log"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

const (
	holdRetryWait = 2 * time.Second
	// The hold outlives a job by one claim, or by this long when no claim is answered.
	nextClaimWait = 15 * time.Second
	// The sleep notices are asked for again after this long when macOS refused them.
	sleepNoticesRetryWait = time.Minute
)

// sleepRecord is the part of machine.Tracker that hears of sleep and of the hold.
type sleepRecord interface {
	WillSleep()
	Woke()
	SetKeepAwake(held bool)
}

// FollowMac holds the Mac awake for running jobs and stops them before it sleeps, until ctx ends. It runs beside Run.
func (p *Pauser) FollowMac(ctx context.Context, mac machine.Mac, record sleepRecord) {
	held := make(chan struct{})
	go func() {
		defer close(held)
		p.keepAwake(ctx, mac.NewHold(), record.SetKeepAwake)
	}()
	defer func() { <-held }()
	for logged := false; ctx.Err() == nil; logged = true {
		err := mac.FollowSleep(ctx, func(ctx context.Context) { p.beforeSleep(ctx, record) }, record.Woke)
		if err != nil && !logged {
			log.Printf("agent: the Mac's sleep is not noticed in advance, trying again every %v: %v", sleepNoticesRetryWait, err)
		}
		pass(ctx, sleepNoticesRetryWait)
	}
}

// keepAwake holds the Mac while a job runs, and until the claim after it found nothing, if the machine's state allows it.
func (p *Pauser) keepAwake(ctx context.Context, hold machine.Hold, tell func(held bool)) {
	held, failed, jobs := false, false, 0
	for {
		p.until(ctx, func() bool {
			jobs = p.running()
			return held != (p.mayHold && (jobs > 0 || len(p.awaited) > 0))
		})
		stopping := ctx.Err() != nil
		if stopping && !held {
			return
		}
		change := hold.Take
		if held {
			change = hold.Release
		}
		if err := change(); err != nil {
			if !failed {
				log.Printf("agent: %v", err)
			}
			if stopping {
				return // macOS drops the hold with this process
			}
			failed = true
			pass(ctx, holdRetryWait)
			continue
		}
		held, failed = !held, false
		tell(held)
		if held {
			log.Printf("agent: the Mac is kept awake: %d job(s) running", jobs)
		} else {
			log.Printf("agent: the Mac is no longer kept awake: %d job(s) running", jobs)
		}
	}
}

// awaitedClaim is the claim that follows the end of a job in the same queue.
type awaitedClaim struct {
	jobEnds int
	limit   *time.Timer
}

// awaitClaim keeps the hold after a job, so that the Mac does not sleep before the next one is found. It needs p.mu held.
func (p *Pauser) awaitClaim(release bool) {
	if !p.mayHold || p.mode != machine.ModeWork {
		return
	}
	p.stopAwaiting(release)
	p.jobEnds++
	ended := p.jobEnds
	p.awaited[release] = awaitedClaim{ended, time.AfterFunc(nextClaimWait, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.awaited[release].jobEnds == ended {
			p.stopAwaiting(release)
			p.broadcast()
		}
	})}
}

// claimAnswered takes in the end of a claim. One that began before the job ended says nothing about what comes next.
// A found job holds the Mac by itself. It needs p.mu held.
func (p *Pauser) claimAnswered(c *claimCall, release bool) {
	if awaited, ok := p.awaited[release]; ok && !c.failed && c.jobEnds >= awaited.jobEnds {
		p.stopAwaiting(release)
	}
}

// awaitNoClaim and stopAwaiting need p.mu held.
func (p *Pauser) awaitNoClaim() {
	for release := range p.awaited {
		p.stopAwaiting(release)
	}
}

func (p *Pauser) stopAwaiting(release bool) {
	if awaited, ok := p.awaited[release]; ok {
		awaited.limit.Stop()
		delete(p.awaited, release)
	}
}

// running counts the jobs that no pause has stopped. It needs p.mu held.
func (p *Pauser) running() int {
	n := 0
	for job := range p.jobs {
		if job.paused == nil {
			n++
		}
	}
	return n
}

// beforeSleep pauses the agent and returns when its jobs are stopped and given back and the server was told, or when
// ctx ends. The Mac sleeps after it returns.
func (p *Pauser) beforeSleep(ctx context.Context, record sleepRecord) {
	noticed := time.Now()
	p.mu.Lock()
	jobs := p.running()
	p.mu.Unlock()
	record.WillSleep()
	settled := p.until(ctx, func() bool {
		// Run may still have to take in the newest state.
		state, _ := p.watcher.Watch()
		current := !state.Decided || p.reason == state.Decision.Reason
		return current && p.mode == machine.ModePaused && len(p.jobs) == 0 && len(p.claims) == 0 && p.reported == p.turn
	})
	unfinished := ""
	if !settled {
		unfinished = ", not everything was finished"
	}
	log.Printf("agent: the Mac goes to sleep: %d job(s) stopped, sleep allowed after %d ms%s", jobs, time.Since(noticed).Milliseconds(), unfinished)
}

func pass(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}
