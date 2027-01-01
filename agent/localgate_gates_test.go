// Tests the start of the gates program with real processes: a fake program and a fake git, both shell scripts.
package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Both scripts write what they do to $HOME/log. until_file waits for a file of the test, for 60 s at the most, so that
// a broken order fails the test and does not hang it.
const scriptHead = `#!/bin/sh
say() { echo "$1" >> "$HOME/log"; }
until_file() { n=0; while [ ! -e "$HOME/$1" ] && [ $n -lt 1200 ]; do sleep 0.05; n=$((n+1)); done; }
on() { [ ! -e "$HOME/$1.sh" ] || . "$HOME/$1.sh"; }
`

const gitScript = scriptHead + `
on git
case "$1" in
rev-parse) echo ` + gatePin + `;;
status) on status; say verified; touch "$HOME/verified";;
clone) mkdir .git;;
fetch) on fetch; say fetched;;
clean) on clean; say checked-out; touch "$HOME/checked-out";;
esac
`

const gatesScript = scriptHead + `
echo $$ > "$HOME/gates.pid"
echo "$*" > "$HOME/arguments"
say asked; touch "$HOME/asked"
on gates
if read -r line && [ "$line" = go ]; then
  say go; touch "$HOME/judging"
  on judge
  echo "CI Scope: PASSED"; echo '{"results":[{"id":"x","status":"passed"}]}'
  exit 0
fi
say stopped
echo "CI Scope: FAILED — stopped before the checkout was ready"
exit 2
`

// stopWithin sets how long the gates program may take to stop.
func stopWithin(t *testing.T, limit time.Duration) {
	before := gatesStopLimit
	gatesStopLimit = limit
	t.Cleanup(func() { gatesStopLimit = before })
}

// gatesProgram is a real runner whose git and gates program are the scripts above.
type gatesProgram struct {
	*testing.T
	runner       *GateScriptRunner
	home, binary string
	exit         int // of the gates program
}

func newGatesProgram(t *testing.T) *gatesProgram {
	t.Helper()
	patientLocks(t)
	stopWithin(t, testLimit)
	f := &gatesProgram{T: t, home: t.TempDir(), exit: -1}
	t.Setenv("HOME", f.home)
	// With a slash at the end, as somebody may write it in the plist.
	f.runner = NewGateScriptRunner(filepath.Join(f.home, "workspace"), filepath.Join(f.home, "copy", "gates")+"/", gatePin)
	f.binary = filepath.Join(f.home, "copy", "bin", gatePin, "ci-scope")
	f.runner.run = func(ctx context.Context, dir, name string, arguments ...string) ([]byte, error) {
		output, err := execCommand(ctx, dir, name, arguments...)
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && name == f.binary {
			f.exit = exit.ExitCode()
		}
		return output, err
	}
	f.write(".local/bin/git", gitScript)
	f.write("copy/bin/"+gatePin+"/ci-scope", gatesScript)
	f.write("copy/gates/README", "")
	return f
}

func (f *gatesProgram) write(name, text string) {
	f.Helper()
	path := filepath.Join(f.home, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o700)); err != nil {
		f.Fatal(err)
	}
}

func (f *gatesProgram) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.home, name))
	return strings.TrimSpace(string(data))
}

func (f *gatesProgram) log() []string { return strings.Fields(f.read("log")) }

// run ends the test when the job does not end.
func (f *gatesProgram) run(ctx context.Context) (LocalGateReport, error) {
	f.Helper()
	var report LocalGateReport
	done := make(chan error, 1)
	go func() {
		var err error
		report, err = f.runner.Run(ctx, gateJob())
		done <- err
	}()
	return report, ended(f.T, done)
}

// wantNoGates checks that nothing of the process group of the gates program is left.
func (f *gatesProgram) wantNoGates() {
	f.Helper()
	group, err := strconv.Atoi(f.read("gates.pid"))
	if err != nil || group <= 1 {
		f.Fatalf("the gates program did not start: %v", err)
	}
	waitFor(f.T, "the group of the gates program to end", func() bool { return syscall.Kill(-group, 0) == syscall.ESRCH })
}

func (f *gatesProgram) wantNoGo() {
	f.Helper()
	if slices.Contains(f.log(), "go") {
		f.Errorf("the gates program got go: %v", f.log())
	}
}

func TestTheServerIsAskedDuringTheFetchAndGoComesAfterEverything(t *testing.T) {
	// The one that is to end last waits for the other one and then takes its time, so that an early go is seen.
	for name, test := range map[string]struct {
		scripts map[string]string
		want    []string
	}{
		"the verification ends last": {
			map[string]string{"fetch.sh": "until_file asked; sleep 0.5", "status.sh": "until_file checked-out; sleep 0.5"},
			[]string{"asked", "fetched", "checked-out", "verified", "go"},
		},
		"the checkout ends last": {
			map[string]string{"fetch.sh": "until_file asked; until_file verified; sleep 0.5", "status.sh": "until_file asked", "clean.sh": "sleep 0.5"},
			[]string{"asked", "verified", "fetched", "checked-out", "go"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			for script, text := range test.scripts {
				f.write(script, text)
			}
			report, err := f.run(t.Context())
			if err != nil || report.Status != "passed" {
				t.Fatalf("report %+v, err %v", report, err)
			}
			if got := f.log(); !slices.Equal(got, test.want) {
				t.Errorf("order %v, want %v", got, test.want)
			}
			wantArguments := "check --event pull_request --tier push --base " + gateBase + " --head " + gateHead +
				" --repository ForkHorizon/Example --root " + filepath.Join(f.home, "workspace", "ForkHorizon__Example") + " --json --start-on-stdin"
			if got := f.read("arguments"); got != wantArguments {
				t.Errorf("arguments %q, want %q", got, wantArguments)
			}
		})
	}
}

func TestWithoutACheckoutOrGoodGatesTheProgramIsToldToStop(t *testing.T) {
	// After the program has started, or there would be nothing to stop.
	fetch := "until_file asked; echo no such commit; exit 1"
	dirty := "until_file asked; echo ' M scripts/x.py'"
	for name, test := range map[string]struct {
		scripts map[string]string
		want    string
	}{
		"the fetch fails":     {map[string]string{"fetch.sh": fetch}, "git fetch failed: no such commit"},
		"the gates are dirty": {map[string]string{"status.sh": dirty}, "ci-gates checkout ROOT has local changes, refusing unpinned code: M scripts/x.py"},
		// The gates were checked first before, so their error still goes first.
		"both": {map[string]string{"fetch.sh": fetch, "status.sh": dirty}, "ci-gates checkout ROOT has local changes, refusing unpinned code: M scripts/x.py"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			for script, text := range test.scripts {
				f.write(script, text)
			}
			_, err := f.run(t.Context())
			want := strings.ReplaceAll(test.want, "ROOT", f.runner.GatesRoot)
			if _, ok := errors.AsType[*environmentError](err); !ok || err.Error() != want {
				t.Errorf("err = %v, want %s", err, want)
			}
			f.wantNoGates()
			f.wantNoGo()
			if f.exit != 2 || !slices.Contains(f.log(), "stopped") {
				t.Errorf("exit %d, log %v: the program was not told to stop", f.exit, f.log())
			}
		})
	}
}

func TestAProgramThatDoesNotStopIsKilled(t *testing.T) {
	f := newGatesProgram(t)
	stopWithin(t, time.Millisecond)
	f.write("gates.sh", "sleep 900 & wait")
	f.write("fetch.sh", "until_file asked; exit 1")
	if _, err := f.run(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "git fetch failed") {
		t.Errorf("err = %v", err)
	}
	f.wantNoGates()
	f.wantNoGo()
}

func TestACancelledJobStopsTheGatesProgram(t *testing.T) {
	hang := "sleep 900 & wait"
	for name, test := range map[string]struct {
		scripts map[string]string
		wait    []string
		judging bool
	}{
		// It does not read its input, so only the cancel can end it.
		"before the checkout is ready": {map[string]string{"gates.sh": hang, "fetch.sh": `touch "$HOME/fetching"; ` + hang}, []string{"asked", "fetching"}, false},
		"during the checks":            {map[string]string{"judge.sh": hang}, []string{"judging"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			for script, text := range test.scripts {
				f.write(script, text)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var report LocalGateReport
			done := make(chan error, 1)
			go func() {
				var err error
				report, err = f.runner.Run(ctx, gateJob())
				done <- err
			}()
			for _, file := range test.wait {
				waitFor(t, file, func() bool { return exists(filepath.Join(f.home, file)) })
			}
			cancel()
			if err := ended(t, done); (err == nil) != test.judging || report.Status == "passed" {
				t.Errorf("report %+v, err %v", report, err)
			}
			f.wantNoGates()
			if !test.judging {
				f.wantNoGo()
			}
		})
	}
}

func TestWithoutTheBinaryNothingStarts(t *testing.T) {
	for name, breakIt := range map[string]func(path string) error{
		"missing":        os.Remove,
		"not executable": func(path string) error { return os.Chmod(path, 0o600) },
		"a folder":       func(path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			f.write(".local/bin/python3", scriptHead+"say python3")
			f.write("git.sh", "say git")
			if err := breakIt(f.binary); err != nil {
				t.Fatal(err)
			}
			_, err := f.run(t.Context())
			want := "gates binary for " + gatePin[:12] + " is missing: run ci-scope upgrade in ~/.ci-scope/gates"
			if _, ok := errors.AsType[*environmentError](err); !ok || err.Error() != want {
				t.Errorf("err = %v, want %s", err, want)
			}
			if started := f.log(); len(started) > 0 || exists(f.runner.WorkspaceRoot) {
				t.Errorf("started %v", started)
			}
		})
	}
}

func TestAnInvalidJobDoesNotReachTheProgram(t *testing.T) {
	f := newGatesProgram(t)
	f.write("git.sh", "say git")
	job := gateJob()
	job.Repository = "--root=x/y"
	if _, err := f.runner.Run(t.Context(), job); err == nil || !strings.Contains(err.Error(), "invalid repository") {
		t.Errorf("err = %v", err)
	}
	if started := f.log(); len(started) > 0 {
		t.Errorf("started %v", started)
	}
}

func TestAProgramThatEndsBeforeTheCheckoutIsReady(t *testing.T) {
	t.Run("an error is reported as before", func(t *testing.T) {
		f := newGatesProgram(t)
		f.write("gates.sh", `echo "CI Scope: FAILED — the config digest does not match"; touch "$HOME/over"; exit 2`)
		f.write("fetch.sh", "until_file over; sleep 0.5")
		report, err := f.run(t.Context())
		if err != nil || report.Status != "failed" || !strings.Contains(report.Summary, "digest") {
			t.Errorf("report %+v, err %v", report, err)
		}
	})
	t.Run("a pass does not count", func(t *testing.T) {
		f := newGatesProgram(t)
		f.write("gates.sh", `echo "CI Scope: PASSED"; echo '{"results":[{"id":"x","status":"passed"}]}'; exit 0`)
		if report, err := f.run(t.Context()); err == nil || !strings.Contains(err.Error(), "without waiting for the checkout") {
			t.Errorf("report %+v, err %v", report, err)
		}
	})
}

func TestOnlyTheGatesProgramGetsTheStateRootAndTheDisposableCheckout(t *testing.T) {
	own := func(text string) []string {
		var found []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "CI_SCOPE_") && line != "CI_SCOPE_ACTIVITY=1" {
				found = append(found, line)
			}
		}
		slices.Sort(found)
		return found
	}
	for name, test := range map[string]struct {
		root string
		want []string
	}{
		"set":   {"/state root", []string{"CI_SCOPE_DISPOSABLE_CHECKOUT=1", "CI_SCOPE_STATE_ROOT=/state root"}},
		"unset": {"", []string{"CI_SCOPE_DISPOSABLE_CHECKOUT=1"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			t.Setenv("CI_SCOPE_STATE_ROOT", test.root)
			t.Setenv("CI_SCOPE_CREDENTIAL_ID", "stays with the agent")
			f.write("gates.sh", `env > "$HOME/gates.env"`)
			f.write("git.sh", `env >> "$HOME/git.env"`)
			if _, err := f.run(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := own(f.read("gates.env")); !slices.Equal(got, test.want) {
				t.Errorf("the gates program got %q, want %q", got, test.want)
			}
			if got := own(f.read("git.env")); f.read("git.env") == "" || len(got) > 0 {
				t.Errorf("git got %q", got)
			}
		})
	}
}

func TestTheDiskGuardWaitsUntilTheCommandMayUseItsFolder(t *testing.T) {
	size, interval := maxWorkspaceBytes, diskGuardInterval
	maxWorkspaceBytes, diskGuardInterval = -1, time.Millisecond // every look finds too much
	defer func() { maxWorkspaceBytes, diskGuardInterval = size, interval }()
	held := make(chan struct{})
	ctx := withCommandInput(t.Context(), commandInput{held: held})
	if output, err := execCommand(ctx, t.TempDir(), "sh", "-c", "sleep 0.5; echo fine"); err != nil || string(output) != "fine\n" {
		t.Errorf("before: %q, %v", output, err)
	}
	close(held)
	if _, err := execCommand(ctx, t.TempDir(), "sh", "-c", "sleep 60"); err == nil || !strings.HasPrefix(err.Error(), "stopped: ") {
		t.Errorf("after: %v", err)
	}
}

func TestACommandWithAFullPathIsNotLookedUp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	pinned := filepath.Join(t.TempDir(), "ci-scope")
	for path, text := range map[string]string{pinned: "pinned", filepath.Join(home, ".local", "bin", pinned): "another"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("#!/bin/sh\necho "+text+"\n"), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := execCommand(t.Context(), home, pinned); err != nil || string(output) != "pinned\n" {
		t.Errorf("%q, %v", output, err)
	}
}

func TestNotesAfterTheResultsDoNotHideThem(t *testing.T) {
	const notes = `echo "CI Scope: output not saved: open /x: permission denied" >&2; echo "CI Scope: test total not saved: no space" >&2; `
	passed := `echo "CI Scope: PASSED — 1 of 1"; echo '{"configVersion":4,"results":[{"id":"x","status":"passed"}]}'; `
	failed := `echo "CI Scope: FAILED — x"; echo '{"configVersion":4,"results":[{"id":"x","status":"failed","detail":"raw","unstructured":true,"excerpt":"ValueError: bad config value"}]}'; `
	check := func(status, detail string) []LocalGateCheck {
		return []LocalGateCheck{{ID: "x", Status: status, Required: true, Detail: detail}}
	}
	for name, test := range map[string]struct {
		script string
		want   LocalGateReport
	}{
		"passed": {passed + notes + "exit 0", LocalGateReport{Status: "passed", Summary: "CI Scope: PASSED — 1 of 1", Checks: check("passed", ""), ConfigVersion: 4}},
		// The detail is the model's: it found the results too.
		"failed": {failed + notes + "exit 1", LocalGateReport{Status: "failed", Summary: "CI Scope: FAILED — x", Checks: check("failed", "explained"), ConfigVersion: 4}},
		"no results": {`echo "CI Scope: FAILED — no config"; ` + notes + "exit 2",
			LocalGateReport{Status: "failed", Summary: "CI Scope: FAILED — no config", Checks: []LocalGateCheck{}}},
		"JSON of somebody else before the verdict": {`echo output; echo '{"results":[{"id":"x","status":"passed"}]}'; echo "CI Scope: FAILED — a test not saved: y"; exit 0`,
			LocalGateReport{Status: "failed", Summary: "CI Scope: FAILED — CI Scope: FAILED — a test not saved: y", Checks: []LocalGateCheck{}}},
		"results and then a crash": {passed + `echo "fatal error: out of memory" >&2; exit 0`,
			LocalGateReport{Status: "failed", Summary: "CI Scope: PASSED — 1 of 1", Checks: []LocalGateCheck{}}},
		"results without a verdict": {`echo '{"results":[{"id":"x","status":"passed"}]}'; ` + notes + "exit 0",
			LocalGateReport{Status: "failed", Summary: "CI Scope: FAILED — CI Scope: test total not saved: no space", Checks: []LocalGateCheck{}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatesProgram(t)
			f.write("judge.sh", test.script)
			f.runner.now = func() time.Time { return time.UnixMilli(42) }
			f.runner.Enrich = &Enricher{Local: answer(`{"cause":"explained"}`, nil)}
			test.want.CompletedAt = 42
			if report, err := f.run(t.Context()); err != nil || !reflect.DeepEqual(report, test.want) {
				t.Errorf("report %+v, err %v\nwant   %+v", report, err, test.want)
			}
		})
	}
}
