// Sleep and wake of the Mac, and the hold that keeps it from falling asleep by idleness.
package machine

import (
	"context"
	"time"
)

// Wake says how awake the Mac is.
type Wake string

const (
	WakeFull Wake = "full"
	// WakeDark is a background wake (Power Nap): the display stays dark and the Mac sleeps again within seconds.
	WakeDark    Wake = "dark"
	WakeUnknown Wake = "unknown"

	// HoldName is how the hold is listed by `pmset -g assertions`.
	HoldName = "CI Scope agent: running a check"

	// sleepAnswerLimit leaves room below the 5 s that the agent may delay a sleep.
	sleepAnswerLimit = 4500 * time.Millisecond
	// wakeNoticeWait: a Mac that is fully awake for so long after a will-sleep notice did not go to sleep.
	wakeNoticeWait = time.Minute
)

// Hold keeps the Mac from idle sleep between Take and Release. It never keeps the display on nor prevents the sleep of
// a closed lid, and macOS drops it when the process ends. One goroutine at a time may use it.
type Hold interface {
	Take() error
	Release() error
}

// Mac is what the source of a real machine gives besides the signals.
type Mac interface {
	// FollowSleep calls sleep before every sleep of the Mac, which waits for it until its context ends, and woke after
	// every full wake. It blocks until ctx ends (then it returns nil) or the notices cannot be had.
	FollowSleep(ctx context.Context, sleep func(context.Context), woke func()) error
	Wake() Wake
	NewHold() Hold
}

// The power messages that matter, numbered as in power_darwin.h.
const (
	powerCanSleep = iota + 1
	powerWillSleep
	powerWoke
)

// answer handles one power message. The question whether the Mac can sleep is always allowed, at once.
func answer(ctx context.Context, message int, allow func(), sleep func(context.Context), woke func()) {
	switch message {
	case powerCanSleep:
		allow()
	case powerWillSleep:
		defer allow()
		announce(ctx, sleep)
	case powerWoke:
		woke()
	}
}

// announce gives sleep its time and does not wait longer, whatever it does.
func announce(ctx context.Context, sleep func(context.Context)) {
	ctx, cancel := context.WithTimeout(ctx, sleepAnswerLimit)
	done := make(chan struct{})
	go func() {
		defer cancel()
		defer close(done)
		sleep(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// wakeOf reads the capabilities the kernel lists for the system: in a background wake those of the display are missing.
func wakeOf(capabilities int) Wake {
	const processor, graphics = 1, 2
	switch {
	case capabilities < 0 || capabilities&processor == 0:
		return WakeUnknown
	case capabilities&graphics == 0:
		return WakeDark
	}
	return WakeFull
}

// sleepNotice remembers an announced sleep until the Mac is fully awake again.
type sleepNotice struct {
	announced bool
	at        Moment
	// woke is the time of the wake notice; zero before it.
	woke Moment
}

// over says whether a reading made at read, with the Mac this awake, was made after the sleep. Besides the wake notice
// a full wake counts after the Mac has slept, or has not slept for long: a lost notice must not stop the agent for good.
func (n sleepNotice) over(read Moment, wake Wake) bool {
	if n.woke != (Moment{}) && read.Continuous >= n.woke.Continuous {
		return true
	}
	awake := read.Awake - n.at.Awake
	slept := read.Continuous - n.at.Continuous - awake
	return wake == WakeFull && (slept > sleptLimit || awake > wakeNoticeWait)
}
