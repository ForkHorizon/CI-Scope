// Tests that a cancelled gate gets SIGTERM first, so it can stop the check commands it runs in sessions of their own.
package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelAsksTheGateToStopBeforeKillingIt(t *testing.T) {
	dir := t.TempDir()
	stopped := filepath.Join(dir, "stopped")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	// Stands in for the ci-gates CLI: on SIGTERM it cleans up (writes the file) and exits.
	_, _ = execCommand(ctx, dir, "/bin/sh", "-c", "trap 'echo yes > stopped; exit 143' TERM; sleep 30 & wait")
	if data, _ := os.ReadFile(stopped); string(data) != "yes\n" {
		t.Fatalf("the gate never got SIGTERM to clean up its check commands (file: %q)", data)
	}
}

func TestCancelStillKillsAGateThatIgnoresSIGTERM(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, _ = execCommand(ctx, t.TempDir(), "/bin/sh", "-c", "trap '' TERM; sleep 300 & wait")
	if elapsed := time.Since(started); elapsed > gateStopGrace+3*time.Minute {
		t.Fatalf("a gate ignoring SIGTERM was not killed after the grace period: %s", elapsed)
	}
}
