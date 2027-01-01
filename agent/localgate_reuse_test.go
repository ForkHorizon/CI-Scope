// Tests that a checkout stays usable after a run was stopped in the middle of its work.
package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

func gitIn(t *testing.T, dir string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", arguments, err, output)
	}
	return strings.TrimSpace(string(output))
}

// reuseFixture is a real runner on a local bare repository, with a shell script in the place of the gates program.
type reuseFixture struct {
	runner   *GateScriptRunner
	job      LocalGateJob
	checkout string
	mark     string
	cloneErr error
}

func newReuseFixture(t *testing.T) *reuseFixture {
	t.Helper()
	patientLocks(t)
	home, source, gates := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for dir, file := range map[string]string{source: "main.txt", gates: "README"} {
		gitIn(t, dir, "init", "-q")
		if err := os.WriteFile(filepath.Join(dir, file), []byte("clean\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "add", ".")
		gitIn(t, dir, "commit", "-q", "-m", "one")
	}
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, source, "clone", "-q", "--bare", source, bare)
	head := gitIn(t, source, "rev-parse", "HEAD")
	f := &reuseFixture{mark: filepath.Join(home, "started")}
	// The first run leaves a mess and hangs, the next one passes only on a clean checkout.
	script := `#!/bin/sh
read -r line && [ "$line" = go ] || exit 2
if [ ! -e "$HOME/started" ]; then
  echo broken > main.txt; echo left > leftover.txt; touch .git/index.lock .git/HEAD.lock
  touch "$HOME/started"
  while [ -e "$HOME/started" ]; do sleep 1; done & wait; exit 1 # ends with the test's folder at the latest
fi
[ "$(cat main.txt)" = clean ] && [ ! -e leftover.txt ] || { echo "CI Scope: FAILED"; echo '{"results":[{"id":"x","status":"failed"}]}'; exit 1; }
echo "CI Scope: PASSED"; echo '{"results":[{"id":"x","status":"passed"}]}'
`
	pin := gitIn(t, gates, "rev-parse", "HEAD")
	bin := filepath.Join(filepath.Dir(gates), "bin", pin)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ci-scope"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	f.runner = NewGateScriptRunner(workspace, gates, pin)
	f.runner.run = func(ctx context.Context, dir, name string, arguments ...string) ([]byte, error) {
		if name == "git" && arguments[0] == "clone" {
			if f.cloneErr != nil {
				// What a clone that was killed leaves behind.
				return nil, errors.Join(f.cloneErr, os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0o700))
			}
			arguments = []string{"clone", "--no-checkout", bare, "."}
		}
		return execCommand(ctx, dir, name, arguments...)
	}
	f.job = LocalGateJob{ID: "a", Repository: "ForkHorizon/Example", HeadRepository: "ForkHorizon/Example", HeadSHA: head, BaseSHA: head}
	f.checkout = filepath.Join(workspace, "ForkHorizon__Example")
	return f
}

func TestTheNextRunAfterAStoppedOnePasses(t *testing.T) {
	f := newReuseFixture(t)
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	defer job.end()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = f.runner.Run(job.ctx, f.job)
	}()
	limit := time.Now().Add(5 * time.Minute)
	for started := false; !started; time.Sleep(10 * time.Millisecond) {
		_, err := os.Stat(f.mark)
		started = err == nil
		if time.Now().After(limit) {
			t.Fatal("the first run did not start")
		}
	}
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonLidClosed})
	<-ended
	if _, err := os.Stat(filepath.Join(f.checkout, ".git", "index.lock")); err != nil {
		t.Fatalf("the stopped run left no lock, so this proves nothing: %v", err)
	}
	if report, err := f.runner.Run(context.Background(), f.job); err != nil || report.Status != "passed" {
		t.Fatalf("report %+v, err %v", report, err)
	}
}

func TestACloneThatWasStoppedIsMadeAgain(t *testing.T) {
	f := newReuseFixture(t)
	if err := os.WriteFile(f.mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.cloneErr = errors.New("signal: killed")
	if _, err := f.runner.Run(context.Background(), f.job); err == nil {
		t.Fatal("the broken clone was accepted")
	}
	f.cloneErr = nil
	if report, err := f.runner.Run(context.Background(), f.job); err != nil || report.Status != "passed" {
		t.Fatalf("report %+v, err %v", report, err)
	}
}

func TestOnlyLocksOfGitItselfAreDropped(t *testing.T) {
	dir := t.TempDir()
	kept := []string{"Cargo.lock", ".git/objects/x.lock", ".git/config"}
	dropped := []string{".git/index.lock", ".git/refs/tags/v1.lock"}
	for _, name := range append(kept, dropped...) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	patientLocks(t)
	dropGitLocks(t.Context(), dir)
	for _, name := range kept {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range dropped {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}
}
