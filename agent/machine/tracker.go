// Holds the current signals and decision and tells others when the decision changes.
package machine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

const (
	// staleAfter: a source silent for this long counts as unreadable. The source reads again every rereadEvery; the
	// room between them is for a loaded Mac, where a process was seen to stall for 44 s.
	staleAfter  = 90 * time.Second
	rereadEvery = 30 * time.Second
	// A source that failed is started again after this long.
	restartEvery = time.Minute
)

// Source delivers a reading at its start, after every change, and again at least every rereadEvery.
type Source interface {
	// Run blocks until ctx ends (then it returns nil) or the signals cannot be watched.
	Run(ctx context.Context, deliver func(Signals)) error
}

// State is the current reading and what follows from it.
type State struct {
	Signals  Signals
	Decision Decision
	// Since is the last change of mode or reason.
	Since time.Time
	// Decided is false until the source has given its first reading or failed; the decision is then a stand-in.
	Decided bool
}

// Tracker owns the state. Its methods may be called from any goroutine.
type Tracker struct {
	// OnUpdate, when set before Run, is called from Run's goroutine after every change of a signal or the decision.
	OnUpdate func(State)

	source   Source
	settings Settings
	clock    func() Moment

	mu      sync.Mutex
	state   State
	decided bool
	// problem is why the source gives nothing, or ""; it is logged once.
	problem string
	changed chan struct{}
}

// NewTracker makes a tracker that says paused until Run has received a first reading.
func NewTracker(source Source, settings Settings) *Tracker {
	t := &Tracker{source: source, settings: settings, clock: Now, changed: make(chan struct{})}
	t.state = State{Signals: Unknown(), Since: time.Now(),
		Decision: Decision{Mode: ModePaused, Reason: ReasonLidClosed, Detail: "the signals have not been read yet"}}
	return t
}

// Watch returns the state and a channel that is closed at the first decision and at every
// change of the mode, the reason or MayKeepAwake after it.
func (t *Tracker) Watch() (State, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state, t.changed
}

// MayClaim is the MayClaim check of the gate and release workers: true only in ModeWork, on a reading
// made since the Mac last woke. The wake itself makes the source read again.
func (t *Tracker) MayClaim(ctx context.Context) (bool, string) {
	if ctx.Err() != nil {
		return false, "the agent is stopping"
	}
	state, _ := t.Watch()
	if state.Decision.Mode != ModeWork {
		return false, state.Decision.Detail
	}
	why := distrust(state.Signals.At, t.clock())
	return why == "", why
}

// Run follows the source until ctx ends. It does not wait for a source that hangs in a system call.
func (t *Tracker) Run(ctx context.Context) {
	if t.settings.StateFile != "" {
		written := make(chan struct{})
		kick := make(chan struct{}, 1)
		go func() {
			defer close(written)
			t.writeStateFile(ctx, kick)
		}()
		defer func() { <-written }()
		t.follow(ctx, kick)
		return
	}
	t.follow(ctx, nil)
}

func (t *Tracker) follow(ctx context.Context, kick chan<- struct{}) {
	readings, failed := make(chan Signals), make(chan error, 1)
	run := func() {
		failed <- t.source.Run(ctx, func(s Signals) {
			select {
			case readings <- s:
			case <-ctx.Done():
			}
		})
	}
	go run()
	stale := time.NewTimer(staleAfter)
	defer stale.Stop()
	var restart <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-readings:
			stale.Reset(staleAfter)
			t.update(s, "", kick)
		case <-stale.C:
			select {
			case s := <-readings:
				// This process stalled, not the source.
				stale.Reset(staleAfter)
				t.update(s, "", kick)
			default:
				t.update(Unknown(), fmt.Sprintf("no reading of the signals for %v", staleAfter), kick)
			}
		case err := <-failed:
			stale.Stop()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				err = errors.New("the source ended")
			}
			t.update(Unknown(), fmt.Sprintf("the signals cannot be read: %v", err), kick)
			restart = time.After(restartEvery)
		case <-restart:
			restart = nil
			stale.Reset(staleAfter)
			go run()
		}
	}
}

// update takes a reading in; problem, when set, replaces the detail of the decision.
func (t *Tracker) update(s Signals, problem string, kick chan<- struct{}) {
	t.mu.Lock()
	before, first := t.state, !t.decided
	// A problem is logged when it begins and, whatever is decided then, when it is over.
	tell := first || problem != t.problem
	t.decided, t.problem = true, problem
	decision := Decide(s, t.settings.BatteryMinPercent, before.Decision.BatteryLow)
	if problem != "" {
		decision.Detail = problem
	}
	turned := decision.Mode != before.Decision.Mode || decision.Reason != before.Decision.Reason
	state := State{Signals: s, Decision: decision, Since: before.Since, Decided: true}
	if turned {
		state.Since = time.Now()
	}
	t.state = state
	if first || turned || decision.MayKeepAwake != before.Decision.MayKeepAwake {
		close(t.changed)
		t.changed = make(chan struct{})
	}
	t.mu.Unlock()

	if turned || tell {
		if decision.Mode == ModeWork {
			log.Printf("agent: may work: %s", decision.Detail)
		} else {
			log.Printf("agent: %s (%s): %s", decision.Mode, decision.Reason, decision.Detail)
		}
	}
	// The time of a reading alone is no change.
	same := before.Signals
	same.At = s.At
	if !first && same == s && before.Decision == decision {
		return
	}
	select {
	case kick <- struct{}{}:
	default:
	}
	if t.OnUpdate != nil {
		t.OnUpdate(state)
	}
}
