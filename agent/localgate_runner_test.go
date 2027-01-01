// Tests for the gate script runner with a scripted git and gates program.
package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	gateHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	gateBase = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gatePin  = "cccccccccccccccccccccccccccccccccccccccc"
)

type recordedCommand struct {
	dir  string
	line string
}

type scriptedCommands struct {
	mu      sync.Mutex
	calls   []recordedCommand
	judged  bool // the gates program was told to go
	gitHead string
	dirty   string
	cliOut  string
	cliErr  error
	failOn  string
}

func (s *scriptedCommands) run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	s.mu.Lock()
	s.calls = append(s.calls, recordedCommand{dir, line})
	s.mu.Unlock()
	switch {
	case line == "git rev-parse HEAD":
		return []byte(s.gitHead + "\n"), nil
	case strings.HasPrefix(line, "git status"):
		return []byte(s.dirty), nil
	case s.failOn != "" && strings.HasPrefix(line, s.failOn):
		return []byte("boom"), errors.New("exit status 1")
	case isGatesProgram(name):
		if !toldToGo(ctx) {
			return nil, errors.New("exit status 2")
		}
		s.judged = true
		return []byte(s.cliOut), s.cliErr
	}
	return nil, nil
}

// scriptedGates gives the folder of a ci-gates copy with the program of gatePin beside it. Its commands are scripted.
func scriptedGates(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "gates")
	program := filepath.Join(filepath.Dir(root), "bin", gatePin, "ci-scope")
	if err := errors.Join(os.MkdirAll(filepath.Dir(program), 0o700), os.WriteFile(program, nil, 0o700)); err != nil {
		t.Fatal(err)
	}
	return root
}

func isGatesProgram(name string) bool { return filepath.Base(name) == "ci-scope" }

// toldToGo waits as the gates program does.
func toldToGo(ctx context.Context) bool {
	line, err := io.ReadAll(commandInputFrom(ctx).stdin)
	return err == nil && string(line) == "go\n"
}

func newScriptedRunner(t *testing.T, commands *scriptedCommands) *GateScriptRunner {
	t.Helper()
	runner := NewGateScriptRunner(t.TempDir(), scriptedGates(t), gatePin)
	runner.run = commands.run
	runner.now = func() time.Time { return time.UnixMilli(42) }
	return runner
}

func gateJob() LocalGateJob {
	return LocalGateJob{ID: "job-1", Repository: "ForkHorizon/Example", PullRequest: 3, HeadSHA: gateHead, BaseSHA: gateBase}
}

const passingOutput = "CI Scope: PASSED — 2 of 2 checks passed\n" +
	`{"results":[{"id":"protected-files","status":"passed","detail":""},{"id":"code-linter","status":"passed","detail":""}]}` + "\n"

func TestRunnerChecksOutTheHeadAndRunsTheCLIWithPinnedRevisions(t *testing.T) {
	commands := &scriptedCommands{gitHead: gatePin, cliOut: passingOutput}
	runner := newScriptedRunner(t, commands)
	report, err := runner.Run(context.Background(), gateJob())
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "passed" || len(report.Checks) != 2 || !report.Checks[0].Required || report.CompletedAt != 42 {
		t.Fatalf("report = %#v", report)
	}
	var lines []string
	for _, call := range commands.calls {
		lines = append(lines, call.line)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"git clone --no-checkout https://github.com/ForkHorizon/Example.git .",
		"git fetch --quiet origin " + gateBase + " " + gateHead,
		"git checkout --quiet --detach --force " + gateHead,
		"git clean -ffdxq",
		"/bin/" + gatePin + "/ci-scope check --event pull_request --tier push --base " + gateBase + " --head " + gateHead,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing command %q in:\n%s", want, joined)
		}
	}
}

func TestRunnerFetchesInsteadOfCloningWhenTheWorkspaceExists(t *testing.T) {
	commands := &scriptedCommands{gitHead: gatePin, cliOut: passingOutput}
	runner := newScriptedRunner(t, commands)
	if err := os.MkdirAll(filepath.Join(runner.WorkspaceRoot, "ForkHorizon__Example", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), gateJob()); err != nil {
		t.Fatal(err)
	}
	for _, call := range commands.calls {
		if strings.HasPrefix(call.line, "git clone") {
			t.Fatalf("cloned although the workspace exists: %s", call.line)
		}
	}
}

func TestRunnerRefusesUnpinnedOrModifiedGates(t *testing.T) {
	wrong := &scriptedCommands{gitHead: "dddddddddddddddddddddddddddddddddddddddd"}
	if _, err := newScriptedRunner(t, wrong).Run(context.Background(), gateJob()); err == nil || !strings.Contains(err.Error(), "expected pinned") {
		t.Fatalf("err = %v, want a pin error", err)
	}
	dirty := &scriptedCommands{gitHead: gatePin, dirty: " M scripts/code-linter.py\n"}
	if _, err := newScriptedRunner(t, dirty).Run(context.Background(), gateJob()); err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("err = %v, want a dirty checkout error", err)
	}
	if wrong.judged || dirty.judged {
		t.Fatal("the gates program was told to go although the gates are not the pinned ones")
	}
}

func TestRunnerRejectsJobsThatCouldInjectArguments(t *testing.T) {
	for name, mutate := range map[string]func(*LocalGateJob){
		"repository path":  func(j *LocalGateJob) { j.Repository = "../../etc/passwd" },
		"repository flag":  func(j *LocalGateJob) { j.Repository = "--upload-pack=x/y" },
		"short commit":     func(j *LocalGateJob) { j.HeadSHA = "abc" },
		"commit with flag": func(j *LocalGateJob) { j.BaseSHA = "--output=/tmp/x" + strings.Repeat("a", 24) },
	} {
		commands := &scriptedCommands{gitHead: gatePin}
		job := gateJob()
		mutate(&job)
		if _, err := newScriptedRunner(t, commands).Run(context.Background(), job); err == nil {
			t.Fatalf("%s: expected the job to be rejected", name)
		}
		for _, call := range commands.calls {
			if strings.HasPrefix(call.line, "git fetch") || strings.HasPrefix(call.line, "git clone") {
				t.Fatalf("%s: ran %q for a rejected job", name, call.line)
			}
		}
	}
}

func TestRunnerReportsAFailingCheck(t *testing.T) {
	out := "CI Scope: FAILED — protected-files: modified Cargo.toml\n" +
		`{"results":[{"id":"protected-files","status":"failed","detail":"modified Cargo.toml"},{"id":"code-linter","status":"passed","detail":""}]}` + "\n"
	commands := &scriptedCommands{gitHead: gatePin, cliOut: out, cliErr: errors.New("exit status 1")}
	report, err := newScriptedRunner(t, commands).Run(context.Background(), gateJob())
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "failed" || report.Checks[0].Status != "failed" || !strings.Contains(report.Summary, "modified Cargo.toml") {
		t.Fatalf("report = %#v", report)
	}
}

func TestRunnerTurnsToolErrorsIntoAFailedReport(t *testing.T) {
	commands := &scriptedCommands{gitHead: gatePin, cliOut: "CI Scope: FAILED — the config digest does not match; refusing to use it\n", cliErr: errors.New("exit status 2")}
	report, err := newScriptedRunner(t, commands).Run(context.Background(), gateJob())
	if err != nil || report.Status != "failed" || len(report.Checks) != 0 || !strings.Contains(report.Summary, "digest") {
		t.Fatalf("report = %#v, err = %v", report, err)
	}
	empty := &scriptedCommands{gitHead: gatePin, cliOut: "", cliErr: errors.New("python3: not found")}
	report, _ = newScriptedRunner(t, empty).Run(context.Background(), gateJob())
	if report.Status != "failed" || !strings.Contains(report.Summary, "not found") {
		t.Fatalf("report = %#v", report)
	}
}

func TestRunnerNeverPassesWhenTheCLIFailedEvenIfResultsLookGreen(t *testing.T) {
	commands := &scriptedCommands{gitHead: gatePin, cliOut: passingOutput, cliErr: errors.New("exit status 1")}
	report, _ := newScriptedRunner(t, commands).Run(context.Background(), gateJob())
	if report.Status != "failed" {
		t.Fatalf("status = %q, want failed when the process exited non-zero", report.Status)
	}
}

func TestRunnerSurfacesGitFailures(t *testing.T) {
	commands := &scriptedCommands{gitHead: gatePin, failOn: "git fetch"}
	if _, err := newScriptedRunner(t, commands).Run(context.Background(), gateJob()); err == nil || !strings.Contains(err.Error(), "git fetch failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestReportUsesLastLineOfACrashAndEnvironmentErrorsAreMarked(t *testing.T) {
	r := &GateScriptRunner{now: func() time.Time { return time.UnixMilli(1) }}
	got := r.report([]byte("Traceback (most recent call last):\n  File x\nValueError: bad config"), errors.New("exit 1"))
	if !strings.Contains(got.Summary, "ValueError: bad config") {
		t.Fatalf("summary = %q", got.Summary)
	}
	w := &LocalGateWorker{now: func() time.Time { return time.UnixMilli(1) }}
	env := w.finalReport(LocalGateReport{}, &environmentError{"ci-gates is at abc"}, false)
	if !env.Environment || !strings.Contains(env.Summary, "ENVIRONMENT ERROR") || !strings.Contains(env.Summary, "ci-gates is at abc") {
		t.Fatalf("summary = %q", env.Summary)
	}
}

func TestGateSearchPathCoversHomebrew(t *testing.T) {
	if !strings.Contains(GateSearchPath(), "/opt/homebrew/bin") {
		t.Fatalf("GateSearchPath = %q", GateSearchPath())
	}
}

func TestLookGatePathFindsHomebrewTools(t *testing.T) {
	if path, err := LookGatePath("python3"); err != nil || !strings.HasPrefix(path, "/opt/homebrew/bin/") {
		t.Skipf("python3 not under Homebrew on this machine: %q %v", path, err)
	}
}

func TestClipEndsKeepsTheFailingTail(t *testing.T) {
	long := strings.Repeat("test ok ", 80) + "panicked at main.rs:219: timed out reading a daemon frame"
	got := clipEnds(long, 240)
	if len(got) > 240 || !strings.HasSuffix(got, "timed out reading a daemon frame") || !strings.HasPrefix(got, "test ok") {
		t.Fatalf("clipEnds = %q (%d bytes)", got, len(got))
	}
	if short := clipEnds("  a   b ", 240); short != "a b" {
		t.Fatalf("short text changed: %q", short)
	}
	if !utf8.ValidString(clipEnds(strings.Repeat("é", 400), 240)) {
		t.Fatal("clipEnds split a multi-byte rune")
	}
}

func TestCleanKeepsBuildCachesOnlyForTheRepositoryItself(t *testing.T) {
	own := LocalGateJob{Repository: "ForkHorizon/Kopumi", HeadRepository: "forkhorizon/kopumi"}
	if got := strings.Join(cleanArguments(own), " "); got != "clean -ffdxq -e .build -e node_modules -e .gradle -e build -e target -e .venv" {
		t.Fatalf("same repository: %s", got)
	}
	for _, head := range []string{"", "someone/Kopumi"} {
		job := LocalGateJob{Repository: "ForkHorizon/Kopumi", HeadRepository: head}
		if got := strings.Join(cleanArguments(job), " "); got != "clean -ffdxq" {
			t.Fatalf("head %q must get a full clean, got %s", head, got)
		}
	}
}
