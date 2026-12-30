// Keeps the workers from claiming pull request checks and releases while the Mac's lid is closed.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

// A hanging ioreg must not hold the claim loop: it is killed after lidReadLimit, and a child of it that still holds
// the output pipe is waited for no longer than lidPipeLimit.
const (
	lidReadLimit = 2 * time.Second
	lidPipeLimit = time.Second
)

var clamshellState = regexp.MustCompile(`"AppleClamshellState" = (\S+)`)

type lidState string

const (
	lidOpen   lidState = "open"
	lidClosed lidState = "closed"
	// lidUnknown counts as closed: a signal that cannot be read never lets work start.
	lidUnknown lidState = "unreadable"
)

// AppleClamshellCausesSleep = No is not used to allow a closed lid at a desk: it is also No without an external display,
// while another program denies system sleep (seen here with Internet Sharing).

// lidGate answers "may I claim now, and why not" from the lid. All claim loops share one, so a change is logged once.
type lidGate struct {
	read  func(ctx context.Context) ([]byte, error)
	limit time.Duration
	mu    sync.Mutex
	last  lidState
}

// NewLidGate returns the MayClaim check of the gate and release workers, which reads the lid with ioreg. A machine
// without ioreg or without a lid sensor (any non-macOS build) never may claim.
func NewLidGate() func(ctx context.Context) (bool, string) {
	return newLidGate(readClamshell).mayClaim
}

func newLidGate(read func(ctx context.Context) ([]byte, error)) *lidGate {
	return &lidGate{read: read, limit: lidReadLimit, last: lidOpen}
}

func readClamshell(ctx context.Context) ([]byte, error) {
	return lidCommand(ctx, "/usr/sbin/ioreg", "-r", "-k", "AppleClamshellState", "-d", "1")
}

func lidCommand(ctx context.Context, name string, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, name, arguments...)
	command.WaitDelay = lidPipeLimit
	return command.Output()
}

func (g *lidGate) mayClaim(ctx context.Context) (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, g.limit)
	defer cancel()
	output, err := g.read(readCtx)
	if ctx.Err() != nil {
		// The agent is stopping: the broken-off reading says nothing about the lid.
		return false, "the agent is stopping"
	}
	state := lidUnknown
	switch {
	case err == nil:
		state, err = parseClamshell(output)
	case readCtx.Err() != nil:
		err = fmt.Errorf("ioreg did not answer in %v", g.limit)
	}
	reason := ""
	switch state {
	case lidClosed:
		reason = "the lid is closed"
	case lidUnknown:
		reason = fmt.Sprintf("the lid cannot be read, treated as closed: %v", err)
	}
	if state != g.last {
		g.last = state
		if state == lidOpen {
			log.Printf("agent: the lid is open, claiming jobs again")
		} else {
			log.Printf("agent: not claiming jobs: %s", reason)
		}
	}
	return state == lidOpen, reason
}

// parseClamshell says open only when every value present is a plain No.
func parseClamshell(output []byte) (lidState, error) {
	matches := clamshellState.FindAllSubmatch(output, -1)
	if len(matches) == 0 {
		return lidUnknown, errors.New("ioreg shows no AppleClamshellState")
	}
	state := lidOpen
	for _, match := range matches {
		switch value := string(match[1]); value {
		case "No":
		case "Yes":
			state = lidClosed
		default:
			return lidUnknown, fmt.Errorf("ioreg shows AppleClamshellState = %q", clip(value, 40))
		}
	}
	return state, nil
}
