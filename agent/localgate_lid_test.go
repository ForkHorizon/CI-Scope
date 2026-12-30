// Tests that no pull request check is claimed while the lid is closed or cannot be read.
package agent

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	ioregOpen   = "+-o IOPMrootDomain  <class IOPMrootDomain>\n    {\n      \"AppleClamshellCausesSleep\" = Yes\n      \"AppleClamshellState\" = No\n    }\n"
	ioregClosed = "+-o IOPMrootDomain  <class IOPMrootDomain>\n    {\n      \"AppleClamshellCausesSleep\" = No\n      \"AppleClamshellState\" = Yes\n    }\n"
)

type claimCounter struct {
	fakeGateServer
	claims int
}

func (c *claimCounter) Claim(ctx context.Context, leaseID string) (*LocalGateJob, error) {
	c.claims++
	return c.fakeGateServer.Claim(ctx, leaseID)
}

// lidFixture is a worker whose lid reading is whatever output and err say at that moment.
type lidFixture struct {
	server *claimCounter
	worker *LocalGateWorker
	gate   *lidGate
	output string
	err    error
	logged bytes.Buffer
}

func newLidFixture(t *testing.T, output string) *lidFixture {
	t.Helper()
	f := &lidFixture{output: output, server: &claimCounter{fakeGateServer: fakeGateServer{job: &LocalGateJob{ID: "job-1"}}}}
	f.gate = newLidGate(func(context.Context) ([]byte, error) { return []byte(f.output), f.err })
	// The fake answers at once; a stalled test process must not turn its answer into a timeout.
	f.gate.limit = 5 * time.Minute
	f.worker = NewLocalGateWorker(f.server, fakeGateRunner{report: LocalGateReport{Status: "passed"}})
	f.worker.MayClaim = f.gate.mayClaim
	previous := log.Writer()
	log.SetOutput(&f.logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	return f
}

func (f *lidFixture) poll(t *testing.T, wantFound bool) {
	t.Helper()
	before := f.server.claims
	found, err := f.worker.RunOnce(context.Background())
	if err != nil || found != wantFound {
		t.Fatalf("found = %v, err = %v; want found = %v", found, err, wantFound)
	}
	if claimed := f.server.claims > before; claimed != wantFound {
		t.Fatalf("claimed = %v, want %v", claimed, wantFound)
	}
}

func (f *lidFixture) wantLog(t *testing.T, parts ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(f.logged.String()), "\n")
	if len(lines) != len(parts) {
		t.Fatalf("logged %d lines, want %d:\n%s", len(lines), len(parts), f.logged.String())
	}
	for i, part := range parts {
		if !strings.Contains(lines[i], part) {
			t.Errorf("line %d = %q, want it to contain %q", i, lines[i], part)
		}
	}
}

func TestWorkerDoesNotClaimWithTheLidClosed(t *testing.T) {
	f := newLidFixture(t, ioregClosed)
	f.poll(t, false)
}

func TestWorkerClaimsWithTheLidOpen(t *testing.T) {
	f := newLidFixture(t, ioregOpen)
	f.poll(t, true)
	if len(f.server.completed) != 1 || f.logged.Len() != 0 {
		t.Fatalf("completed = %d, logged = %q", len(f.server.completed), f.logged.String())
	}
}

func TestWorkerClaimsAgainOnceTheLidOpensAndLogsEachChangeOnce(t *testing.T) {
	f := newLidFixture(t, ioregClosed)
	for range 3 {
		f.poll(t, false)
	}
	f.output = ioregOpen
	for range 3 {
		f.poll(t, true)
	}
	f.wantLog(t, "the lid is closed", "the lid is open")
}

func TestWorkerDoesNotClaimWhenTheLidCannotBeRead(t *testing.T) {
	for name, reading := range map[string]struct {
		output string
		err    error
		log    string
	}{
		"command fails":   {ioregOpen, errors.New("exit status 1"), "exit status 1"},
		"empty output":    {"", nil, "no AppleClamshellState"},
		"key absent":      {strings.ReplaceAll(ioregOpen, "AppleClamshellState", "Other"), nil, "no AppleClamshellState"},
		"unknown value":   {strings.ReplaceAll(ioregOpen, "= No", "= Maybe"), nil, "Maybe"},
		"value like open": {strings.ReplaceAll(ioregOpen, "= No", "= None"), nil, "None"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLidFixture(t, reading.output)
			f.err = reading.err
			for range 3 {
				f.poll(t, false)
			}
			f.wantLog(t, reading.log)
		})
	}
}

func TestAHangingLidReadingIsCutOffAndCountsAsClosed(t *testing.T) {
	f := newLidFixture(t, ioregOpen)
	f.gate.limit = time.Millisecond
	f.gate.read = func(ctx context.Context) ([]byte, error) {
		if _, limited := ctx.Deadline(); !limited {
			t.Error("the reading has no time limit")
			return []byte(ioregOpen), nil
		}
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	}
	f.poll(t, false)
	f.wantLog(t, "did not answer in 1ms")
}

func TestAChildHoldingThePipeDoesNotHoldTheReading(t *testing.T) {
	// The shell exits at once; its child keeps stdout open. Without the pipe limit this returns 10 minutes later.
	pidFile := filepath.Join(t.TempDir(), "pid")
	_, err := lidCommand(context.Background(), "/bin/sh", "-c", `sleep 600 & echo $! > "$0"`, pidFile)
	pid, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	child, convertErr := strconv.Atoi(strings.TrimSpace(string(pid)))
	if convertErr != nil {
		t.Fatal(convertErr)
	}
	if killErr := syscall.Kill(child, syscall.SIGKILL); killErr != nil {
		t.Errorf("could not stop the child: %v", killErr)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("err = %v, want %v", err, exec.ErrWaitDelay)
	}
}

func TestAClosedReadingWinsOverAnOpenOne(t *testing.T) {
	for name, output := range map[string]string{"closed first": ioregClosed + ioregOpen, "open first": ioregOpen + ioregClosed} {
		t.Run(name, func(t *testing.T) {
			f := newLidFixture(t, output)
			f.poll(t, false)
			f.wantLog(t, "the lid is closed")
		})
	}
}

func TestWorkersSharingOneLidCheckLogAChangeOnce(t *testing.T) {
	f := newLidFixture(t, ioregClosed)
	releases := NewReleaseWorker(&fakeReleaseServer{}, t.TempDir())
	releases.MayClaim = f.gate.mayClaim
	for _, output := range []string{ioregClosed, ioregOpen} {
		f.output = output
		f.poll(t, output == ioregOpen)
		if _, err := releases.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	f.wantLog(t, "the lid is closed", "the lid is open")
}

func TestAStoppingAgentLogsNothingAboutTheLid(t *testing.T) {
	f := newLidFixture(t, ioregOpen)
	f.err = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if may, _ := f.gate.mayClaim(ctx); may || f.logged.Len() != 0 {
		t.Fatalf("may = %v, logged = %q", may, f.logged.String())
	}
}

func TestReleaseWorkerClaimsOnlyWithTheLidOpen(t *testing.T) {
	for name, reading := range map[string]struct {
		output string
		claims bool
	}{
		"open":       {ioregOpen, true},
		"closed":     {ioregClosed, false},
		"unreadable": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLidFixture(t, reading.output)
			// The invalid tag makes a claimed release fail before it runs any command.
			server := &fakeReleaseServer{job: &ReleaseJob{ID: "job-1", Tag: "invalid"}}
			worker := NewReleaseWorker(server, t.TempDir())
			worker.MayClaim = f.gate.mayClaim
			found, err := worker.RunOnce(context.Background())
			// The fake hands its job out once, so a job still there was never claimed.
			if claimed := server.job == nil; err != nil || found != reading.claims || claimed != reading.claims {
				t.Fatalf("found = %v, claimed = %v, err = %v; want %v", found, claimed, err, reading.claims)
			}
		})
	}
}
