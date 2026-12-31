// Tests the move of the shared ci-gates checkout to its pin with real git, stopped in the middle of its checkout.
package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

const testLimit = 5 * time.Minute

// patientLocks keeps a machine that stalls from failing a test on the time lsof takes.
func patientLocks(t *testing.T) {
	before := gitUsersLimit
	gitUsersLimit = testLimit
	t.Cleanup(func() { gitUsersLimit = before })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(testLimit); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// gatesFixture is a ci-gates checkout at its first commit. A checkout of the second or third one updates a.txt and then
// waits in m.txt until go exists.
type gatesFixture struct {
	runner                *GateScriptRunner
	root, control         string
	first, second, latest string
}

func newGatesFixture(t *testing.T) *gatesFixture {
	t.Helper()
	patientLocks(t)
	t.Setenv("HOME", t.TempDir())
	f := &gatesFixture{root: filepath.Join(t.TempDir(), "gates"), control: t.TempDir()}
	source := t.TempDir()
	gitIn(t, source, "init", "-q")
	gitIn(t, source, "config", "uploadpack.allowAnySHA1InWant", "true")
	commit := func(text string, added ...string) string {
		for _, name := range append([]string{"a.txt", "m.txt", "z.txt"}, added...) {
			if err := os.WriteFile(filepath.Join(source, name), []byte(text+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		gitIn(t, source, "add", "-A")
		gitIn(t, source, "commit", "-q", "-m", text)
		return gitIn(t, source, "rev-parse", "HEAD")
	}
	if err := os.WriteFile(filepath.Join(source, ".gitattributes"), []byte("m.txt filter=slow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.first = commit("one")
	gitIn(t, source, "clone", "-q", source, f.root)
	f.second = commit("two", "added-by-two.txt")
	if err := os.Remove(filepath.Join(source, "added-by-two.txt")); err != nil {
		t.Fatal(err)
	}
	f.latest = commit("three")
	slow := filepath.Join(f.control, "slow.sh")
	// Ends with the test's folder at the latest.
	script := "cd '" + f.control + "' && ps -o pgid= -p $$ > group && touch started\nwhile [ -e started ] && [ ! -e go ]; do sleep 0.05; done\ncat\n"
	if err := os.WriteFile(slow, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.root, "config", "filter.slow.smudge", "/bin/sh '"+slow+"'")
	f.runner = NewGateScriptRunner(t.TempDir(), f.root, f.second)
	t.Cleanup(func() { f.letGo(t) })
	return f
}

func (f *gatesFixture) letGo(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.control, "go"), nil, 0o600); err != nil {
		t.Error(err)
	}
}

// verify begins the check of the gates that starts every job.
func (f *gatesFixture) verify(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.runner.verifyGates(ctx) }()
	return done
}

func (f *gatesFixture) waitHalfway(t *testing.T) {
	t.Helper()
	waitFor(t, "the checkout to get halfway", func() bool { return exists(filepath.Join(f.control, "started")) })
}

// kill ends the checkout as a crash of the Mac would.
func (f *gatesFixture) kill(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.control, "group"))
	if err != nil {
		t.Fatal(err)
	}
	group, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || group <= 1 || group == syscall.Getpgrp() {
		t.Fatalf("group %d, %v", group, err)
	}
	if err := syscall.Kill(-group, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// broken checks that the checkout really is a mix of two commits, or the test proves nothing.
func (f *gatesFixture) broken(t *testing.T) {
	t.Helper()
	if head, changed := gitIn(t, f.root, "rev-parse", "HEAD"), gitIn(t, f.root, "status", "--porcelain"); head != f.first || changed == "" {
		t.Fatalf("not halfway: head %s, changes %q", head, changed)
	}
}

func (f *gatesFixture) wantAt(t *testing.T, sha string) {
	t.Helper()
	if head, changed := gitIn(t, f.root, "rev-parse", "HEAD"), gitIn(t, f.root, "status", "--porcelain"); head != sha || changed != "" {
		t.Fatalf("head %s, want %s; changes %q", head, sha, changed)
	}
	if exists(filepath.Join(f.root, ".git", syncMarker)) {
		t.Fatal("the marker is still there")
	}
}

func ended(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(testLimit):
		t.Fatal("the check of the gates did not end")
		return nil
	}
}

// runningJob gives a job of a working Mac and what pauses it.
func runningJob(t *testing.T) (*activeJob, func()) {
	t.Helper()
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	t.Cleanup(job.end)
	return job, func() {
		pauser.decide(t.Context(), machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonLidClosed})
	}
}

func TestAPauseLetsTheMoveOfTheGatesFinish(t *testing.T) {
	f := newGatesFixture(t)
	before := gatesMoveLimit
	gatesMoveLimit = testLimit
	defer func() { gatesMoveLimit = before }()
	job, pause := runningJob(t)
	done := f.verify(job.ctx)
	f.waitHalfway(t)
	pause()
	f.letGo(t)
	if err := ended(t, done); err == nil {
		t.Fatal("the job went on after the pause")
	}
	f.wantAt(t, f.second)
}

func TestAMoveThatHangsIsStoppedAndTheNextJobFinishesIt(t *testing.T) {
	f := newGatesFixture(t)
	before := gatesMoveLimit
	gatesMoveLimit = time.Millisecond
	defer func() { gatesMoveLimit = before }()
	job, pause := runningJob(t)
	done := f.verify(job.ctx)
	f.waitHalfway(t)
	pause()
	if err := ended(t, done); err == nil {
		t.Fatal("the job went on after the pause")
	}
	f.letGo(t)
	if err := ended(t, f.verify(t.Context())); err != nil {
		t.Fatal(err)
	}
	f.wantAt(t, f.second)
}

func TestAMoveCutShortByACrashIsFinishedByTheNextJob(t *testing.T) {
	for name, pinMoved := range map[string]bool{"same pin": false, "the pin moved on": true} {
		t.Run(name, func(t *testing.T) {
			f := newGatesFixture(t)
			done := f.verify(t.Context())
			f.waitHalfway(t)
			f.kill(t)
			if err := ended(t, done); err == nil {
				t.Fatal("a killed move counted as done")
			}
			f.broken(t)
			f.letGo(t)
			want := f.second
			if pinMoved {
				want = f.latest
				f.runner.GatesSHA = want
			}
			if err := ended(t, f.verify(t.Context())); err != nil {
				t.Fatal(err)
			}
			f.wantAt(t, want)
		})
	}
}

func TestLocalEditsOfTheGatesAreNeverOverwritten(t *testing.T) {
	for name, marker := range map[string]string{"no marker": "", "a marker cut short": "12ab"} {
		t.Run(name, func(t *testing.T) {
			f := newGatesFixture(t)
			f.letGo(t)
			edited := filepath.Join(f.root, "a.txt")
			if err := os.WriteFile(edited, []byte("mine\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if marker != "" {
				if err := os.WriteFile(filepath.Join(f.root, ".git", syncMarker), []byte(marker), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := ended(t, f.verify(t.Context())); err == nil || !strings.Contains(err.Error(), "local changes") {
					t.Fatalf("err = %v, want local changes", err)
				}
			}
			if data, err := os.ReadFile(edited); err != nil || string(data) != "mine\n" {
				t.Fatalf("the edit is lost: %q, %v", data, err)
			}
		})
	}
}

func TestALockOfALiveGitStays(t *testing.T) {
	patientLocks(t)
	before := gitLockWait
	gitLockWait = 0
	defer func() { gitLockWait = before }()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	// Runs in the checkout until its input ends, like a maintenance in the background.
	live := exec.Command("git", "cat-file", "--batch")
	live.Dir = dir
	input, err := live.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "packed-refs.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "git to be seen", func() bool { used, err := gitWorksIn(t.Context(), dir); return used && err == nil })
	dropGitLocks(t.Context(), dir)
	kept := exists(lock)
	if err := errors.Join(input.Close(), live.Wait()); err != nil {
		t.Fatal(err)
	}
	dropGitLocks(t.Context(), dir)
	if !kept || exists(lock) {
		t.Fatalf("kept beside a live git %v, still there after it %v", kept, exists(lock))
	}
}
