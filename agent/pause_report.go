// Tells the server when this Mac stops and starts taking jobs.
package agent

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// callRoute makes a call to a route an older server may lack.
func (p *Pauser) callRoute(path, task string, call func() error) error {
	p.mu.Lock()
	until := p.missing[path]
	p.mu.Unlock()
	if time.Now().Before(until) {
		return errRouteMissing
	}
	err := call()
	if errors.Is(err, errRouteMissing) {
		p.mu.Lock()
		_, known := p.missing[path]
		p.missing[path] = time.Now().Add(routeMissingWait)
		p.mu.Unlock()
		if !known {
			log.Printf("agent: the server has no %s: needs CI-Scope-Web %s", path, task)
		}
	}
	return err
}

// report sends one state; reason "" is ready.
func (p *Pauser) report(ctx context.Context, reason machine.Reason) error {
	ctx, cancel := context.WithTimeout(ctx, pauseCallLimit)
	defer cancel()
	return p.callRoute(LocalGateStatePath, "task 043", func() error { return p.server.ReportState(ctx, reason) })
}

// tell reports every change between "may take jobs" and not. It is one goroutine, so reports never overtake each other.
func (p *Pauser) tell(ctx context.Context) {
	for seen := 0; p.until(ctx, func() bool { return p.turn != seen }); {
		p.mu.Lock()
		turn, reason := p.turnCtx, p.reason
		seen, p.told.turn = p.turn, p.turn
		quiet := p.mode == machine.ModePaused && reason == machine.ReasonLidClosed
		p.mu.Unlock()
		if reason == machine.ReasonNone {
			p.tellReady(ctx, turn)
			continue
		}
		told := p.tellPaused(turn, reason, quiet)
		if quiet {
			p.until(turn, func() bool { return len(p.jobs) == 0 })
			p.logSummary(ctx, told)
		}
	}
}

func (p *Pauser) logSummary(ctx context.Context, told bool) {
	if ctx.Err() != nil {
		return
	}
	answer := "no"
	if told {
		answer = "yes"
	}
	p.mu.Lock()
	returned := p.returned
	p.mu.Unlock()
	log.Printf("agent: lid closed: %d job(s) given back, server told: %s", returned, answer)
}

// tellReady repeats the report until it succeeds or the state changes. A report still open at that moment is left to
// end by itself; it counts as a call that makes the server take this Mac for ready.
func (p *Pauser) tellReady(ctx, turn context.Context) {
	p.told.reason = machine.ReasonNone
	for retry := time.Duration(0); turn.Err() == nil; {
		p.mu.Lock()
		p.readyCalls++
		p.mu.Unlock()
		done := make(chan error, 1)
		p.calls.Go(func() {
			err := p.report(ctx, machine.ReasonNone)
			p.mu.Lock()
			p.readyCalls--
			p.readyEnded++
			p.broadcast()
			p.mu.Unlock()
			done <- err
		})
		select {
		case <-turn.Done():
			return
		case err := <-done:
			if err == nil {
				return
			}
			retry = waitToRetry(turn, retry, err)
		}
	}
}

// tellPaused reports a pause and says whether the server knows of it. A claim ends before the report or, when it takes
// longer than claimEndWait, is followed by another report, because the claim made the server take this Mac for ready.
func (p *Pauser) tellPaused(turn context.Context, reason machine.Reason, once bool) bool {
	noneOpen := func() bool { return p.readyCalls == 0 }
	first, cancel := context.WithTimeout(turn, claimEndWait)
	p.until(first, noneOpen)
	cancel()
	for retry := time.Duration(0); turn.Err() == nil; {
		p.mu.Lock()
		ended, open := p.readyEnded, p.readyCalls > 0
		p.mu.Unlock()
		if p.told.reason != reason || p.told.readyEnded != ended || open {
			err := p.report(turn, reason)
			if err != nil && !once {
				p.markReported()
				retry = waitToRetry(turn, retry, err)
				continue
			}
			p.told.reason, p.told.readyEnded = reason, ended
			if err != nil {
				p.told.reason = machine.ReasonNone
			}
		}
		if !p.until(turn, noneOpen) {
			break
		}
		p.mu.Lock()
		current := p.readyEnded == ended
		p.mu.Unlock()
		if current {
			break
		}
	}
	p.markReported()
	return p.told.reason == reason
}

// markReported records that the report of this pause was tried, so a coming sleep does not wait for it any longer.
func (p *Pauser) markReported() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reported = p.told.turn
	p.broadcast()
}

// waitToRetry logs the first failure in a row, waits and gives the wait to pass to the next call.
func waitToRetry(ctx context.Context, previous time.Duration, err error) time.Duration {
	wait := nextRetryWait(previous)
	if errors.Is(err, errRouteMissing) {
		wait = routeMissingWait
	} else if previous == 0 && ctx.Err() == nil {
		log.Printf("agent: the server was not told the state of this Mac, trying again: %v", err)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return wait
}
