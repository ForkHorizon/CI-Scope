// Connects the machine's work state to the job loops: no claim unless the Mac may work, and a pause stops what runs.
package agent

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

const (
	// pauseCallLimit bounds each call a pause makes, and a claim still in flight when the pause begins.
	pauseCallLimit = 5 * time.Second
	// A claim means "ready" to the server, so one in flight may end first; the report of a pause waits no longer.
	claimEndWait = time.Second
	// An older server lacks the routes of a pause; it is not asked again for this long.
	routeMissingWait = 10 * time.Minute
)

// errJobReturned tells the loop that the job it had did not run to its end because of a pause.
var errJobReturned = errors.New("the job was given back because the Mac paused")

type machineWatcher interface {
	Watch() (machine.State, <-chan struct{})
}

type pauseServer interface {
	Release(ctx context.Context, jobID, leaseID string, reason machine.Reason) (bool, error)
	ReportState(ctx context.Context, paused machine.Reason) error
}

// Pauser follows the machine's work state for all job loops. A nil Pauser never pauses.
type Pauser struct {
	watcher machineWatcher
	server  pauseServer
	// The system as the throttle sees it, replaced in tests.
	table         func() ([]process, error)
	setBackground func(pid int, on bool) error
	calls         sync.WaitGroup

	mu sync.Mutex
	// changed is closed and replaced at every change of a field below.
	changed chan struct{}
	mode    machine.Mode
	reason  machine.Reason
	// mayHold is whether the Mac may be kept awake for a job.
	mayHold bool
	// throttle is whether the running jobs are slowed down.
	throttle bool
	// jobEnds counts the jobs that ended by themselves; awaited has the queues whose next claim has not answered since.
	jobEnds int
	awaited map[bool]awaitedClaim
	// turn counts the changes of mode or reason; turnCtx ends at the next one. Zero: nothing is decided yet.
	turn    int
	turnCtx context.Context
	endTurn context.CancelFunc
	claims  map[*claimCall]struct{}
	jobs    map[*activeJob]struct{}
	// readyCalls are the open calls that make the server take this Mac for ready, readyEnded those that have ended.
	readyCalls, readyEnded int
	// returned counts the jobs the server took back since the last change.
	returned int
	// reported is the last turn whose pause was reported, also when the server did not take it.
	reported int
	// missing says until when a route the server lacks is left alone.
	missing map[string]time.Time

	// told is what the server was told last; only the goroutine of tell uses it.
	told struct {
		turn       int
		reason     machine.Reason
		readyEnded int
	}
}

// NewPauser makes a Pauser that lets nothing be claimed until Run has seen the first decision.
func NewPauser(watcher machineWatcher, server pauseServer) *Pauser {
	return &Pauser{watcher: watcher, server: server, changed: make(chan struct{}), mode: machine.ModePaused,
		table: processTable, setBackground: setBackground,
		claims: map[*claimCall]struct{}{}, jobs: map[*activeJob]struct{}{}, missing: map[string]time.Time{}, awaited: map[bool]awaitedClaim{}}
}

// Run follows the machine until ctx ends. It never waits for the server or a process, so a pause acts at once.
func (p *Pauser) Run(ctx context.Context) {
	p.calls.Go(func() { p.tell(ctx) })
	defer p.calls.Wait()
	for {
		state, changed := p.watcher.Watch()
		if state.Decided {
			p.decide(ctx, state.Decision)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (p *Pauser) decide(ctx context.Context, decision machine.Decision) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.mayHold != decision.MayKeepAwake {
		p.mayHold = decision.MayKeepAwake
		p.broadcast()
	}
	if p.throttle != decision.Throttle {
		p.throttle = decision.Throttle
		p.broadcast()
	}
	if !decision.MayKeepAwake || decision.Mode != machine.ModeWork {
		p.awaitNoClaim()
	}
	if p.turn > 0 && p.mode == decision.Mode && p.reason == decision.Reason {
		return
	}
	if p.endTurn != nil {
		p.endTurn()
	}
	p.mode, p.reason, p.returned = decision.Mode, decision.Reason, 0
	p.turn++
	p.turnCtx, p.endTurn = context.WithCancel(ctx)
	if p.mode == machine.ModePaused {
		for job := range p.jobs {
			job.pause(p.reason)
		}
	}
	for call := range p.claims {
		call.limit(p.mode != machine.ModeWork)
	}
	p.broadcast()
}

// broadcast needs p.mu held.
func (p *Pauser) broadcast() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// until waits for a condition, which is asked with p.mu held; false when ctx ended first.
func (p *Pauser) until(ctx context.Context, condition func() bool) bool {
	for {
		p.mu.Lock()
		met, changed := condition(), p.changed
		p.mu.Unlock()
		if met {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

// waitWork blocks while the Mac may not work; false when ctx ended.
func (p *Pauser) waitWork(ctx context.Context) bool {
	if p == nil {
		return ctx.Err() == nil
	}
	return p.until(ctx, func() bool { return p.mode == machine.ModeWork }) && ctx.Err() == nil
}

// currentTurn is for rest: it tells a pause that came since.
func (p *Pauser) currentTurn() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.turn
}

// rest waits between two claims. It ends early, with true, when the Mac may work again after a pause that began since
// the turn before.
func (p *Pauser) rest(ctx context.Context, wait time.Duration, before int) bool {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if p == nil {
		<-ctx.Done()
		return false
	}
	return p.until(ctx, func() bool { return p.turn != before && p.mode == machine.ModeWork })
}

// Quiet says that the lid is closed: the agent then makes no call of its own and logs no failed one.
func (p *Pauser) Quiet() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.turn > 0 && p.mode == machine.ModePaused && p.reason == machine.ReasonLidClosed
}

// claimCall is one claim in flight.
type claimCall struct {
	pauser *Pauser
	parent context.Context
	// ctx is for the claim's request; a pause ends it after pauseCallLimit.
	ctx    context.Context
	cancel context.CancelFunc
	// cut ends ctx; nil while the Mac may work.
	cut *time.Timer
	// jobEnds is the Pauser's count when the claim began; failed, set before end, says that the server did not answer.
	jobEnds int
	failed  bool
}

// limit starts or takes back the end of the claim. A claim that is cut may have leased a job nobody then runs, so one
// that outlives a short pause goes on. It needs the Pauser's mu held.
func (c *claimCall) limit(paused bool) {
	switch {
	case paused && c.cut == nil:
		c.cut = time.AfterFunc(pauseCallLimit, c.cancel)
	case !paused && c.cut != nil:
		c.cut.Stop()
		c.cut = nil
	}
}

// beginClaim must come right before every claim; on false no claim may be sent.
func (p *Pauser) beginClaim(ctx context.Context) (*claimCall, bool) {
	call := &claimCall{pauser: p, parent: ctx}
	call.ctx, call.cancel = context.WithCancel(ctx)
	if p == nil {
		return call, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.mode != machine.ModeWork {
		call.cancel()
		return nil, false
	}
	call.jobEnds = p.jobEnds
	p.claims[call] = struct{}{}
	p.readyCalls++
	p.broadcast()
	return call, true
}

// end takes the claim's outcome. A found job counts as running from here on; if the Mac paused during the claim it is
// paused already. With startInHold, for a release, it may still
// start when only a hold began.
func (c *claimCall) end(found, startInHold bool) *activeJob {
	defer c.cancel()
	job := &activeJob{pauser: c.pauser, release: startInHold, stopped: make(chan struct{})}
	job.ctx, job.cancel = context.WithCancelCause(context.WithValue(c.parent, activeJobKey{}, job))
	p := c.pauser
	if p == nil {
		return job
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.claims, c)
	p.readyCalls--
	p.readyEnded++
	p.claimAnswered(c, startInHold)
	if found {
		p.jobs[job] = struct{}{}
		if p.mode == machine.ModePaused || p.mode == machine.ModeHold && !startInHold {
			job.pause(p.reason)
			job.paused.unstarted = true
		}
	}
	p.broadcast()
	return job
}

// giveBack returns a stopped job to the server queue. When that fails the lease runs out, and the server, which knows
// of the pause, queues the job again without counting the attempt.
func (p *Pauser) giveBack(ctx context.Context, jobID, leaseID string, run *pausedRun) {
	run.logStop(jobID)
	p.release(ctx, jobID, leaseID, run.reason)
}

func (p *Pauser) release(ctx context.Context, jobID, leaseID string, reason machine.Reason) {
	// A stopping agent still gives its job back.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pauseCallLimit)
	defer cancel()
	released := false
	err := p.callRoute(LocalGateReleasePath, "task 042", func() (err error) {
		released, err = p.server.Release(ctx, jobID, leaseID, reason)
		return err
	})
	silent := reason == machine.ReasonLidClosed || p.Quiet()
	switch {
	case released:
		p.mu.Lock()
		p.returned++
		p.mu.Unlock()
	case silent || errors.Is(err, errRouteMissing):
	case err != nil:
		log.Printf("agent: job %s was not given back, its lease will run out: %v", jobID, err)
	default:
		log.Printf("agent: the server no longer had job %s with this agent", jobID)
	}
}
