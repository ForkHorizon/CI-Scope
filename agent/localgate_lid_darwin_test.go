// Runs the real lid reading once; whether the lid is open or closed does not matter.
package agent

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

func TestTheRealLidReadingIsUnderstood(t *testing.T) {
	// Generous: this checks the command, not the speed of a loaded machine, which can stall a process for 45 s.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// Asked by class, not by key: a wrong key in readClamshell must fail here, not look like a missing sensor.
	node, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-r", "-c", "IOPMrootDomain", "-d", "1").Output()
	if err != nil || !bytes.Contains(node, []byte("IOPMrootDomain")) {
		t.Fatalf("cannot look for a lid sensor: %v", err)
	}
	hasSensor := bytes.Contains(node, []byte(`"AppleClamshellState"`))
	output, err := readClamshell(ctx)
	for errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		// This process was stalled past the 1 s pipe limit after ioreg had already exited: read again.
		output, err = readClamshell(ctx)
	}
	state := lidUnknown
	if err == nil {
		state, err = parseClamshell(output)
	}
	// A Mac without a lid sensor must read as unknown, which counts as closed.
	if understood := state != lidUnknown; understood != hasSensor {
		t.Fatalf("lid sensor present = %v, but state = %s, err = %v", hasSensor, state, err)
	}
}
