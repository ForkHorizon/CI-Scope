// Worker loop that claims queued pull requests, keeps the lease and reports the result.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

const (
	localGateHeartbeatEvery = 20 * time.Second
	localGateActivityGap    = 4 * time.Second
	// An idle device asks this often, so a new pull request waits about a second for a free slot. An empty claim
	// writes nothing on the server, so this costs one small request per loop.
	localGateIdleWait = 2 * time.Second
	// After an error the wait starts short (one dropped request is no reason to sit out half a minute) and doubles.
	localGateRetryFirst   = 2 * time.Second
	localGateRetryWait    = 30 * time.Second
	localGateCompleteWait = 30 * time.Second
	// How long the server keeps a job for an agent it does not hear from (60_000 in CI-Scope-Web's
	// runner-pool-local-gate-methods.ts); after that it queues the job again and refuses this run's report.
	localGateLease = 60 * time.Second
)

// Why a run was stopped before it finished.
var (
	errRunCancelled = errors.New("the server cancelled the run")
	errLeaseLost    = errors.New("no heartbeat was accepted for longer than the lease (the Mac slept or was offline): stopped the run, the server queues the job again")
)

// gateLease names the lease a heartbeat extends.
type gateLease struct{ jobID, leaseID string }

type localGateServer interface {
	Claim(ctx context.Context, leaseID string) (*LocalGateJob, error)
	Heartbeat(ctx context.Context, requestID, jobID, leaseID string, progress GateProgress) (bool, error)
	Complete(ctx context.Context, jobID, leaseID string, report LocalGateReport) error
}

// LocalGateRunner checks one job and returns the report to publish.
type LocalGateRunner interface {
	Run(ctx context.Context, job LocalGateJob) (LocalGateReport, error)
}

// LocalGateWorker claims queued pull requests and checks them one at a time.
type LocalGateWorker struct {
	Server         localGateServer
	Runner         LocalGateRunner
	HeartbeatEvery time.Duration
	// Capabilities are the tools this device has; sent with every claim when set.
	Capabilities []string
	// MayClaim, when set, is asked right before every claim; on false (with the reason) no claim is sent.
	MayClaim func(ctx context.Context) (bool, string)
	// Pause, when set, stops and gives back the running job and holds back claims while the Mac may not work.
	Pause *Pauser
	// Heat, when set, gives each report the most heat seen during its run.
	Heat  heatRecorder
	newID func(prefix string) (string, error)
	now   func() time.Time
}

func NewLocalGateWorker(server localGateServer, runner LocalGateRunner) *LocalGateWorker {
	return &LocalGateWorker{Server: server, Runner: runner, HeartbeatEvery: localGateHeartbeatEvery, newID: newSchedulerRequestID, now: time.Now}
}

// RunOnce claims and processes at most one job; it reports whether a job was found.
func (w *LocalGateWorker) RunOnce(ctx context.Context) (bool, error) {
	leaseID, err := w.newID("lease")
	if err != nil {
		return false, err
	}
	if w.MayClaim != nil {
		if may, _ := w.MayClaim(ctx); !may {
			return false, nil
		}
	}
	claim, ok := w.Pause.beginClaim(ctx)
	if !ok {
		return false, nil
	}
	job, err := w.claim(claim.ctx, leaseID)
	claim.failed = err != nil
	active := claim.end(err == nil && job != nil, false)
	defer active.end()
	if err != nil || job == nil {
		return false, err
	}
	return true, w.process(ctx, active, *job, leaseID)
}

// process runs a claimed job and ends it on the server in exactly one way: complete, give back, or let the lease run out.
func (w *LocalGateWorker) process(ctx context.Context, active *activeJob, job LocalGateJob, leaseID string) error {
	active.id = job.ID
	if paused := active.pausedRun(); paused != nil {
		w.Pause.giveBack(ctx, job.ID, leaseID, paused)
		return errJobReturned
	}
	runCtx, stop := context.WithCancelCause(active.ctx)
	defer stop(nil)
	heartbeatDone := make(chan struct{})
	progress := newJobProgress()
	go func() {
		defer close(heartbeatDone)
		w.heartbeat(runCtx, stop, gateLease{job.ID, leaseID}, progress)
	}()
	stopHeat := w.recordHeat()
	report, runErr := w.Runner.Run(withProgress(runCtx, progress), job)
	thermal := stopHeat()
	stop(nil)
	<-heartbeatDone
	cause := context.Cause(runCtx)
	if paused, ok := errors.AsType[*pausedRun](cause); ok {
		// Also a run that ended just then: a verdict of a run that was being stopped is worth nothing.
		w.Pause.giveBack(ctx, job.ID, leaseID, paused)
		return errJobReturned
	}
	if errors.Is(cause, errLeaseLost) {
		return fmt.Errorf("%s: %w", job.ID, errLeaseLost)
	}
	cancelled := errors.Is(cause, errRunCancelled)
	if ctx.Err() != nil && !cancelled {
		// The agent is shutting down: leave the lease to expire so the server queues the job again.
		return ctx.Err()
	}
	final := w.finalReport(report, runErr, cancelled)
	if final.Status == "failed" {
		// The throttle alone can break a correct test that has a time limit: the job runs again when the Mac is cool, but
		// only once, or a check that always fails and always heats the Mac would never end.
		switch throttled := active.takeThrottled(); {
		case throttled == 0:
		case job.returnedForHeat():
			log.Printf("agent: job %s failed while throttled again: reported", job.ID)
		default:
			log.Printf("agent: job %s failed while throttled for %d s: given back, not reported", job.ID, wholeSeconds(throttled))
			w.Pause.release(ctx, job.ID, leaseID, machine.ReasonHeat)
			return errJobReturned
		}
	}
	final.Thermal = thermal
	return w.complete(ctx, job.ID, leaseID, final)
}

type capabilityClaimer interface {
	ClaimWith(ctx context.Context, leaseID string, capabilities []string) (*LocalGateJob, error)
}

func (w *LocalGateWorker) claim(ctx context.Context, leaseID string) (*LocalGateJob, error) {
	if claimer, ok := w.Server.(capabilityClaimer); ok && len(w.Capabilities) > 0 {
		return claimer.ClaimWith(ctx, leaseID, w.Capabilities)
	}
	return w.Server.Claim(ctx, leaseID)
}

func (w *LocalGateWorker) heartbeat(ctx context.Context, stop context.CancelCauseFunc, lease gateLease, progress *jobProgress) {
	ticker := time.NewTicker(w.HeartbeatEvery)
	defer ticker.Stop()
	var last time.Time
	// Round(0) drops the monotonic clock, which stands still while the Mac sleeps; the server's lease does not.
	confirmed := w.now().Round(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-progress.changed:
			// A new text is sent at once, but at most every localGateActivityGap: a burst of quick steps is one update.
			if wait := localGateActivityGap - w.now().Sub(last); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
		case <-ticker.C:
		}
		last = w.now()
		requestID, err := w.newID("local-gate-heartbeat")
		if err != nil {
			continue
		}
		activity, checks := progress.Snapshot()
		cancel, err := w.Server.Heartbeat(ctx, requestID, lease.jobID, lease.leaseID, GateProgress{Activity: activity, Checks: checks})
		switch now := w.now().Round(0); {
		case err == nil && cancel:
			stop(errRunCancelled)
			return
		case err == nil:
			confirmed = now
		case now.Sub(confirmed) >= localGateLease:
			// Going on would hold this slot and the repository's checkout for a report the server refuses.
			stop(errLeaseLost)
			return
		}
	}
}

func (w *LocalGateWorker) finalReport(report LocalGateReport, runErr error, cancelled bool) LocalGateReport {
	switch {
	case cancelled:
		return LocalGateReport{Status: "cancelled", Summary: "CI Scope: CANCELLED — the run was stopped before it finished", Checks: []LocalGateCheck{}, CompletedAt: w.now().UnixMilli()}
	case runErr != nil:
		var env *environmentError
		if errors.As(runErr, &env) {
			prefix := "CI Scope: ENVIRONMENT ERROR (your code was not checked) — "
			return LocalGateReport{Status: "failed", Summary: prefix + clip(env.msg, localGateMaxSummary-len(prefix)), Checks: []LocalGateCheck{}, CompletedAt: w.now().UnixMilli(), Environment: true}
		}
		return LocalGateReport{Status: "failed", Summary: fmt.Sprintf("CI Scope: FAILED — %s", clip(runErr.Error(), localGateMaxSummary-len("CI Scope: FAILED — "))), Checks: []LocalGateCheck{}, CompletedAt: w.now().UnixMilli()}
	}
	return report
}

func (w *LocalGateWorker) complete(ctx context.Context, jobID, leaseID string, report LocalGateReport) error {
	// A shutting-down agent still owes the server an answer, so completion does not depend on the run context.
	completeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), localGateCompleteWait)
	defer cancel()
	return w.Server.Complete(completeCtx, jobID, leaseID, report)
}

// Loop processes jobs until ctx ends, waiting when the queue is empty and backing off on errors.
func (w *LocalGateWorker) Loop(ctx context.Context) {
	retry := time.Duration(0)
	for w.Pause.waitWork(ctx) {
		turn := w.Pause.currentTurn()
		found, err := w.RunOnce(ctx)
		wait := time.Duration(0)
		switch {
		case errors.Is(err, errJobReturned):
			retry = 0
			wait = localGateIdleWait
		case err != nil:
			if !w.Pause.Quiet() {
				log.Printf("local gate worker: %v", err)
			}
			retry = nextRetryWait(retry)
			wait = retry
		case !found:
			retry = 0
			wait = localGateIdleWait
		default:
			retry = 0
			log.Printf("local gate worker: finished a job")
		}
		if w.Pause.rest(ctx, wait, turn) {
			retry = 0
		}
	}
}

// nextRetryWait doubles the wait after each error in a row: 2 s, 4 s, ... up to localGateRetryWait.
func nextRetryWait(previous time.Duration) time.Duration {
	if previous <= 0 {
		return localGateRetryFirst
	}
	return min(previous*2, localGateRetryWait)
}
