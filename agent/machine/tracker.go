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
	// HottestC is the smoothed chip temperature in °C; 0 when it cannot be read.
	HottestC float64
	Heat     HeatState
	// Since is the last change of mode or reason.
	Since time.Time
	// Decided is false until the source has given its first reading or failed; the decision is then a stand-in.
	Decided bool
	// KeepAwake is whether the agent holds the Mac awake now.
	KeepAwake bool
}

// Tracker owns the state. Its methods may be called from any goroutine.
type Tracker struct {
	// OnUpdate, when set before Run, is called after every change of a signal, a whole degree or the decision.
	OnUpdate func(State)

	source   Source
	settings Settings
	clock    func() Moment
	// mac is nil when the source is not a real Mac's.
	mac Mac
	// kick asks for a new state file.
	kick chan struct{}

	mu      sync.Mutex
	state   State
	decided bool
	sleep   sleepNotice
	heat    heat
	// awaitHeat: the source has sensors and their first read has neither answered nor failed. Until then nothing is
	// decided, and held keeps the last reading of the signals with its problem.
	awaitHeat bool
	held      *Signals
	heldWhy   string
	// peaks are the running records of RecordPeak.
	peaks map[*Peak]struct{}
	// problem is why the source gives nothing, or ""; it is logged once.
	problem string
	changed chan struct{}
}

// NewTracker makes a tracker that says paused until Run has received a first reading.
func NewTracker(source Source, settings Settings) *Tracker {
	t := &Tracker{source: source, settings: settings, clock: Now, changed: make(chan struct{}), kick: make(chan struct{}, 1), peaks: map[*Peak]struct{}{}}
	if !t.settings.Heat.valid() {
		t.settings.Heat = HeatLimits{HoldC: defaultHeatHoldC, StopC: defaultHeatStopC}
	}
	t.heat.guard.limits = t.settings.Heat
	t.mac, _ = source.(Mac)
	_, t.awaitHeat = source.(Thermometer)
	t.state = State{Signals: Unknown(), Since: time.Now(),
		Decision: Decision{Mode: ModePaused, Reason: ReasonLidClosed, Detail: "the signals have not been read yet"}}
	return t
}

// Mac is the real machine behind the source, or nil.
func (t *Tracker) Mac() Mac { return t.mac }

func (t *Tracker) wake() Wake {
	if t.mac == nil {
		return WakeUnknown
	}
	return t.mac.Wake()
}

// WillSleep turns the decision to paused before it returns; it stays so until a reading made after a full wake.
func (t *Tracker) WillSleep() {
	t.mu.Lock()
	t.sleep = sleepNotice{announced: true, at: t.clock()}
	t.mu.Unlock()
	t.update(nil, "")
}

// Woke is the notice of a full wake. The source reads again by its own notice of it, and that reading decides.
func (t *Tracker) Woke() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sleep.woke = t.clock()
}

// SetKeepAwake records for the state file whether the Mac is held awake.
func (t *Tracker) SetKeepAwake(held bool) {
	t.mu.Lock()
	t.state.KeepAwake = held
	t.mu.Unlock()
	t.writeSoon()
}

func (t *Tracker) writeSoon() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Watch returns the state and a channel that is closed at the first decision and at every
// change of the mode, the reason, MayKeepAwake or Throttle after it.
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
	if t.wake() == WakeDark {
		return false, darkWakeDetail
	}
	why := distrust(state.Signals.At, t.clock())
	return why == "", why
}

// Run follows the source until ctx ends. It does not wait for a source that hangs in a system call.
func (t *Tracker) Run(ctx context.Context) {
	if t.settings.StateFile != "" {
		written := make(chan struct{})
		go func() {
			defer close(written)
			t.writeStateFile(ctx, t.kick)
		}()
		defer func() { <-written }()
	}
	t.follow(ctx)
}

func (t *Tracker) follow(ctx context.Context) {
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
	temperatures := make(chan temperature)
	if thermometer, ok := t.source.(Thermometer); ok {
		go followSensors(ctx, thermometer, t.clock, temperatures)
	}
	stale := time.NewTimer(staleAfter)
	defer stale.Stop()
	var restart <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-readings:
			stale.Reset(staleAfter)
			t.update(&s, "")
		case read := <-temperatures:
			t.mu.Lock()
			t.heat.sample(read, time.Now())
			t.awaitHeat = false
			t.mu.Unlock()
			if !t.update(nil, "") {
				t.writeSoon()
			}
		case <-stale.C:
			select {
			case s := <-readings:
				// This process stalled, not the source.
				stale.Reset(staleAfter)
				t.update(&s, "")
			default:
				t.updateUnknown(fmt.Sprintf("no reading of the signals for %v", staleAfter))
			}
		case err := <-failed:
			stale.Stop()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				err = errors.New("the source ended")
			}
			t.updateUnknown(fmt.Sprintf("the signals cannot be read: %v", err))
			restart = time.After(restartEvery)
		case <-restart:
			restart = nil
			stale.Reset(staleAfter)
			go run()
		}
	}
}

func (t *Tracker) updateUnknown(problem string) {
	unknown := Unknown()
	t.update(&unknown, problem)
}

// update decides anew, by a new reading or, with nil, by the last one. problem, when set, replaces the detail. It says
// whether anything changed for a reader; the state file is then asked for.
func (t *Tracker) update(read *Signals, problem string) bool {
	wake := t.wake()
	t.mu.Lock()
	if t.awaitHeat {
		if read != nil {
			t.held, t.heldWhy = read, problem
		}
		t.mu.Unlock()
		return false
	}
	if read == nil && t.held != nil {
		read, problem = t.held, t.heldWhy
	}
	t.held = nil
	before, first := t.state, !t.decided
	s := before.Signals
	if read != nil {
		s = *read
	} else if problem = t.problem; first {
		t.mu.Unlock()
		return false
	}
	// A problem is logged when it begins and, whatever is decided then, when it is over.
	tell := first || problem != t.problem
	t.decided, t.problem = true, problem
	decision := Decide(s, t.settings.BatteryMinPercent, before.Decision.BatteryLow)
	if problem != "" {
		decision.Detail = problem
	}
	if t.sleep.announced && t.sleep.over(s.At, wake) {
		t.sleep = sleepNotice{}
	}
	decision = asleep(t.heat.guard.apply(decision), t.sleep.announced, wake)
	decision.Detail += t.heat.note
	throttle := decision.Throttle != before.Decision.Throttle
	turned := decision.Mode != before.Decision.Mode || decision.Reason != before.Decision.Reason
	state := State{Signals: s, Decision: decision, Since: before.Since, Decided: true, KeepAwake: before.KeepAwake, HottestC: t.heat.hottestC}
	if turned {
		state.Since = time.Now()
	}
	state.Heat = t.heat.state(decision.Reason, state.Since)
	t.state = state
	for peak := range t.peaks {
		peak.add(state)
	}
	if first || turned || throttle || decision.MayKeepAwake != before.Decision.MayKeepAwake {
		close(t.changed)
		t.changed = make(chan struct{})
	}
	t.mu.Unlock()

	if turned || tell || throttle {
		if decision.Mode == ModeWork {
			log.Printf("agent: may work: %s", decision.Detail)
		} else {
			log.Printf("agent: %s (%s): %s", decision.Mode, decision.Reason, decision.Detail)
		}
	}
	// The time of a reading alone is no change.
	same := before.Signals
	same.At = s.At
	if !first && same == s && before.Decision == decision && before.Heat.Limits.shownDegrees(before.HottestC) == state.Heat.Limits.shownDegrees(state.HottestC) {
		return false
	}
	t.writeSoon()
	if t.OnUpdate != nil {
		t.OnUpdate(state)
	}
	return true
}
