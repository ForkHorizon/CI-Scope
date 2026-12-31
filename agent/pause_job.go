// A claimed job that a pause can stop, and the record of how that went.
package agent

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

type activeJobKey struct{}

// activeJob is a claimed job that a pause can stop. Its ctx carries it to the commands it runs.
type activeJob struct {
	pauser *Pauser
	ctx    context.Context
	cancel context.CancelCauseFunc
	// release: it came from the queue of the releases, not of the gate jobs.
	release bool
	// stopped is closed by a pause, before ctx ends; paused is set before that. Read it through pausedRun.
	stopped chan struct{}
	paused  *pausedRun
	// id names the job in the log; throttled is how long it was slowed down, under the Pauser's mu.
	id        string
	throttled time.Duration
}

// pausedRun gives the pause that stopped the job, or nil. The end of ctx proves nothing: a shutdown ends it too.
func (j *activeJob) pausedRun() *pausedRun {
	select {
	case <-j.stopped:
		return j.paused
	default:
		return nil
	}
}

// pause needs the Pauser's mu held.
func (j *activeJob) pause(reason machine.Reason) {
	if j.paused != nil {
		return
	}
	j.paused = &pausedRun{reason: reason, at: time.Now()}
	close(j.stopped)
	j.cancel(j.paused)
}

func (j *activeJob) end() {
	j.cancel(nil)
	if p := j.pauser; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, ran := p.jobs[j]; ran && j.paused == nil {
			p.awaitClaim(j.release)
		}
		if j.throttled > 0 {
			log.Printf("agent: job %s was throttled for %d s, the Mac was too hot", j.id, wholeSeconds(j.throttled))
		}
		delete(p.jobs, j)
		p.broadcast()
	}
}

// activeJobFrom gives the job a command runs for, or nil outside of one.
func activeJobFrom(ctx context.Context) *activeJob {
	job, _ := ctx.Value(activeJobKey{}).(*activeJob)
	return job
}

// pausedRun is why a run was stopped by a pause, and how that went.
type pausedRun struct {
	reason machine.Reason
	at     time.Time
	// unstarted: the pause came before the run began.
	unstarted bool

	mu sync.Mutex
	// recorded: the pause found a command at work; gone is when its processes had ended.
	recorded     bool
	gone         time.Duration
	killed, left int
}

func (r *pausedRun) Error() string { return fmt.Sprintf("the Mac paused (%s)", r.reason) }

func (r *pausedRun) record(killed, left int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded, r.gone = true, time.Since(r.at)
	r.killed += killed
	r.left += left
}

// logStop writes the one line about a job a pause stopped.
func (r *pausedRun) logStop(jobID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unstarted {
		log.Printf("agent: job %s came when the Mac had paused (%s); it was not started", jobID, r.reason)
		return
	}
	if !r.recorded {
		log.Printf("agent: job %s stopped (%s): it was running no command", jobID, r.reason)
		return
	}
	left := ""
	if r.left > 0 {
		left = fmt.Sprintf(", %d could not be stopped", r.left)
	}
	log.Printf("agent: job %s stopped (%s): its processes were gone after %d ms, %d needed SIGKILL%s", jobID, r.reason, r.gone.Milliseconds(), r.killed, left)
}
