package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

const localGateLeaseMetadataKey = "local-gates.pending-lease"

type localGateReportExecutor interface {
	Execute(context.Context, LocalGateJob) LocalGateReport
}

type LocalGateWorker struct {
	server       *LocalGateServerClient
	store        *SQLiteStore
	executor     localGateReportExecutor
	pollInterval time.Duration
	httpTimeout  time.Duration
	leaseID      string
}

func NewLocalGateWorker(transport schedulerEnvelopeTransport, identity ServerMachineIdentity, fencing ServerFencingFields, revision uint64, store *SQLiteStore, executor localGateReportExecutor, pollInterval, httpTimeout time.Duration) (*LocalGateWorker, error) {
	if store == nil || executor == nil || pollInterval <= 0 || httpTimeout <= 0 {
		return nil, errors.New("local gate worker configuration is incomplete")
	}
	server, err := NewLocalGateServerClient(transport, identity, fencing, revision)
	if err != nil {
		return nil, err
	}
	return &LocalGateWorker{server: server, store: store, executor: executor, pollInterval: pollInterval, httpTimeout: httpTimeout}, nil
}

func (w *LocalGateWorker) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := w.resetPreviousSessionLease(ctx); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		err := w.RunOnce(ctx)
		if err != nil {
			log.Printf("local gate worker operation failed: %v", err)
		}
		if !waitScheduler(ctx, w.nextDelay(err)) {
			return nil
		}
	}
}

func (w *LocalGateWorker) resetPreviousSessionLease(ctx context.Context) error {
	// A new authenticated session fences every old claim; never replay its lease.
	return w.store.PutMetadata(ctx, localGateLeaseMetadataKey, "")
}

func (w *LocalGateWorker) nextDelay(err error) time.Duration {
	if err == nil {
		return w.pollInterval
	}
	var requestErr *schedulerRequestError
	if errors.As(err, &requestErr) && requestErr.retryAfterMs > 0 {
		return boundedSchedulerRetryAfter(requestErr.retryAfterMs)
	}
	return schedulerRetryBase
}

func (w *LocalGateWorker) RunOnce(ctx context.Context) error {
	if w.leaseID == "" {
		if err := w.loadOrCreateLeaseID(ctx); err != nil {
			return err
		}
	}
	claimCtx, cancel := context.WithTimeout(ctx, w.httpTimeout)
	claim, err := w.server.Claim(claimCtx, w.leaseID, w.leaseID)
	cancel()
	if err != nil {
		return err
	}
	if claim.Job == nil {
		return w.clearLease(ctx)
	}
	report := w.runClaimedJob(ctx, *claim.Job)
	return w.complete(ctx, *claim.Job, report)
}

func (w *LocalGateWorker) loadOrCreateLeaseID(ctx context.Context) error {
	value, err := w.store.GetMetadata(ctx, localGateLeaseMetadataKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if value != "" {
		w.leaseID = value
		return nil
	}
	id, err := NewSessionRequestID()
	if err != nil {
		return err
	}
	if err := w.store.PutMetadata(ctx, localGateLeaseMetadataKey, id); err != nil {
		return err
	}
	w.leaseID = id
	return nil
}

func (w *LocalGateWorker) clearLease(ctx context.Context) error {
	w.leaseID = ""
	return w.store.PutMetadata(ctx, localGateLeaseMetadataKey, "")
}

func (w *LocalGateWorker) runClaimedJob(ctx context.Context, job LocalGateJob) LocalGateReport {
	runContext, cancel := context.WithCancel(ctx)
	heartbeatDone := make(chan error, 1)
	go w.heartbeat(runContext, cancel, job, heartbeatDone)
	report := w.executor.Execute(runContext, job)
	cancel()
	heartbeatErr := <-heartbeatDone
	if heartbeatErr != nil && report.Status == "passed" {
		return localGateFailureReport("lease", "local gate lease heartbeat was lost")
	}
	return report
}

func (w *LocalGateWorker) heartbeat(ctx context.Context, cancel context.CancelFunc, job LocalGateJob, done chan<- error) {
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			done <- nil
			return
		case <-ticker.C:
			requestID, err := NewSessionRequestID()
			if err != nil {
				cancel()
				done <- err
				return
			}
			heartbeatContext, stop := context.WithTimeout(ctx, w.httpTimeout)
			var result LocalGateHeartbeatResponse
			result, err = w.server.Heartbeat(heartbeatContext, requestID, job.ID, job.Lease.ID)
			stop()
			if err != nil {
				cancel()
				done <- err
				return
			}
			if result.Cancel {
				cancel()
				done <- nil
				return
			}
		}
	}
}

func (w *LocalGateWorker) complete(ctx context.Context, job LocalGateJob, report LocalGateReport) error {
	if err := report.Validate(); err != nil {
		report = localGateFailureReport("executor", "local gate executor returned an invalid report")
	}
	requestID, err := NewSessionRequestID()
	if err != nil {
		return err
	}
	for {
		completeContext := ctx
		cancel := func() {}
		if ctx.Err() != nil {
			completeContext, cancel = context.WithTimeout(context.Background(), w.httpTimeout)
		} else {
			completeContext, cancel = context.WithTimeout(ctx, w.httpTimeout)
		}
		err = w.server.Complete(completeContext, requestID, job.ID, job.Lease.ID, report)
		cancel()
		if err == nil {
			return w.clearLease(context.Background())
		}
		if ctx.Err() != nil {
			return fmt.Errorf("local gate result delivery is pending: %w", err)
		}
		if !waitScheduler(ctx, w.nextDelay(err)) {
			return ctx.Err()
		}
	}
}
