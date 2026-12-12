// Tests that gate commands cannot leave files behind outside their checkout, nor grow kept caches without bound.
package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandGetsItsOwnTempFolderAndItIsRemovedAfter(t *testing.T) {
	out, err := execCommand(context.Background(), t.TempDir(), "sh", "-c", `touch "$TMPDIR/leak.sqlite" && echo "$TMPDIR"`)
	if err != nil {
		t.Fatal(err)
	}
	temp := strings.TrimSpace(string(out))
	if !strings.Contains(filepath.Base(filepath.Clean(temp)), jobTempPrefix) {
		t.Fatalf("TMPDIR = %q, want a %s folder", temp, jobTempPrefix)
	}
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("the command's temp folder %s outlived it: %v", temp, err)
	}
}

func TestTempFolderIsRemovedEvenWhenLeftReadOnly(t *testing.T) {
	out, err := execCommand(context.Background(), t.TempDir(), "sh", "-c", `mkdir -p "$TMPDIR/mod/x" && touch "$TMPDIR/mod/x/f" && chmod -R a-w "$TMPDIR/mod" && echo "$TMPDIR"`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSpace(string(out))); !os.IsNotExist(err) {
		t.Fatalf("a read-only temp folder survived: %v", err)
	}
}

func TestDiskGuardCountsTheCommandsTempFolder(t *testing.T) {
	savedMax, savedInterval := maxWorkspaceBytes, diskGuardInterval
	maxWorkspaceBytes, diskGuardInterval = 1<<20, 50*time.Millisecond
	t.Cleanup(func() { maxWorkspaceBytes, diskGuardInterval = savedMax, savedInterval })
	started := time.Now()
	_, err := execCommand(context.Background(), t.TempDir(), "sh", "-c", `head -c 3000000 /dev/zero > "$TMPDIR/flood.log"; sleep 30`)
	var stopped *environmentError
	if !errors.As(err, &stopped) || !strings.Contains(stopped.msg, "grew to") || time.Since(started) > 10*time.Second {
		t.Fatalf("a flood into TMPDIR was not stopped promptly: %v after %v", err, time.Since(started))
	}
}

func TestSweepRemovesOnlyOldJobTempFolders(t *testing.T) {
	savedRoot := jobTempRoot
	jobTempRoot = t.TempDir()
	t.Cleanup(func() { jobTempRoot = savedRoot })
	stale := filepath.Join(jobTempRoot, jobTempPrefix+"crashed")
	live := filepath.Join(jobTempRoot, jobTempPrefix+"other-agent")
	other := filepath.Join(jobTempRoot, "someone-else")
	for _, dir := range []string{filepath.Join(stale, "deep"), live, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * staleJobTemp)
	for _, dir := range []string{stale, other} {
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	SweepJobTemp()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("left %s: %v", stale, err)
	}
	for _, dir := range []string{live, other} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("removed %s, which a live command or someone else may use: %v", dir, err)
		}
	}
}

func TestJobTempIsShortEnoughForUnixSockets(t *testing.T) {
	// A test making a socket in a t.TempDir()-like folder of its temp dir must stay under macOS's 104-byte limit.
	script := `import os, socket; d = os.path.join(os.environ["TMPDIR"], "TestServerAcceptsAClient1234567890", "001")
os.makedirs(d); s = socket.socket(socket.AF_UNIX); s.bind(os.path.join(d, "server.sock")); print("bound")`
	out, err := execCommand(context.Background(), t.TempDir(), "python3", "-c", script)
	if err != nil || strings.TrimSpace(string(out)) != "bound" {
		t.Fatalf("socket in the job temp folder: %v\n%s", err, out)
	}
}

func TestRunnerDropsBuildCachesPastHalfTheDiskLimit(t *testing.T) {
	job := gateJob()
	job.HeadRepository = job.Repository
	cleanLine := func(fill int) string {
		commands := &scriptedCommands{gitHead: gatePin, cliOut: passingOutput}
		runner := newScriptedRunner(t, commands)
		checkout := filepath.Join(runner.WorkspaceRoot, "ForkHorizon__Example")
		if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(checkout, "target"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, "target", "cache.bin"), make([]byte, fill), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		var cleans []string
		for _, call := range commands.calls {
			if strings.HasPrefix(call.line, "git clean") {
				cleans = append(cleans, call.line)
			}
		}
		return strings.Join(cleans, " | ")
	}
	savedMax := maxWorkspaceBytes
	maxWorkspaceBytes = 1 << 20
	t.Cleanup(func() { maxWorkspaceBytes = savedMax })
	keep := "git clean -ffdxq -e .build -e node_modules -e .gradle -e build -e target -e .venv"
	if line := cleanLine(1 << 10); line != keep {
		t.Fatalf("a small checkout lost its caches: %s", line)
	}
	if line := cleanLine(800 << 10); line != keep+" | git clean -ffdxq" {
		t.Fatalf("caches past half the limit were kept: %s", line)
	}
}
