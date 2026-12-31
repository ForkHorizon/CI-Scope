// Ends a release build that a pause stopped.
package agent

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// stoppedRelease is a release build a pause stopped. Releases have no way back into the queue, so it ends as failed.
type stoppedRelease struct {
	jobID, leaseID string
	paused         *pausedRun
	at             time.Time
}

// reportStopped tells the server once; a report that does not arrive is owed until the Mac works again.
func (w *ReleaseWorker) reportStopped(ctx context.Context, stopped stoppedRelease) error {
	stopped.paused.logStop(stopped.jobID)
	if err := w.completeStopped(ctx, stopped); err != nil {
		w.owed = &stopped
		if !w.Pause.Quiet() && stopped.paused.reason != machine.ReasonLidClosed {
			log.Printf("release worker: %s is not reported as stopped yet: %v", stopped.jobID, err)
		}
	}
	return errJobReturned
}

func (w *ReleaseWorker) completeStopped(ctx context.Context, stopped stoppedRelease) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pauseCallLimit)
	defer cancel()
	return w.Server.Complete(ctx, stopped.jobID, stopped.leaseID, "failed",
		fmt.Sprintf("CI Scope: STOPPED — the Mac paused (%s) during the release build; push the tag again to retry", stopped.paused.reason))
}

// payOwed sends an owed report. After releaseLease the server has failed the release by itself.
func (w *ReleaseWorker) payOwed(ctx context.Context) {
	if w.owed == nil {
		return
	}
	err := w.completeStopped(ctx, *w.owed)
	if err == nil || time.Since(w.owed.at) > releaseLease {
		w.owed = nil
	}
}
