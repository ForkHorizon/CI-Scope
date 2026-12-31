//go:build darwin && cgo

// Tests -hold-for against what macOS lists.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// linesTo hands every line to the test.
type linesTo chan string

func (c linesTo) Write(line []byte) (int, error) {
	c <- string(line)
	return len(line), nil
}

func holds(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("/usr/bin/pmset", "-g", "assertions").Output()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for line := range strings.Lines(string(out)) {
		if strings.Contains(line, fmt.Sprintf("pid %d(", os.Getpid())) && strings.Contains(line, `PreventUserIdleSystemSleep named: "`+machine.HoldName+`"`) {
			n++
		}
	}
	return n
}

func TestHoldForHoldsAndReleases(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lines, done := make(linesTo, 2), make(chan error, 1)
	go func() { done <- holdFor(ctx, 5*time.Minute, lines) }()
	if line := <-lines; !strings.Contains(line, "taken") || holds(t) != 1 {
		t.Errorf("printed %q, %d holds", line, holds(t))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if line := <-lines; !strings.Contains(line, "released") || holds(t) != 0 {
		t.Errorf("printed %q, %d holds", line, holds(t))
	}
	// The time alone ends it too.
	if err := holdFor(t.Context(), time.Millisecond, lines); err != nil || holds(t) != 0 {
		t.Errorf("%v, %d holds", err, holds(t))
	}
}
