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
	maxWorkspaceBytes, diskGuardInterval = 1<<20, 50*time.Millisecond
	t.Cleanup(func() { maxWorkspaceBytes, diskGuardInterval = 8<<30, 5*time.Second })
	started := time.Now()
	_, err := execCommand(context.Background(), t.TempDir(), "sh", "-c", `head -c 3000000 /dev/zero > "$TMPDIR/flood.log"; sleep 30`)
	var stopped *environmentError
	if !errors.As(err, &stopped) || time.Since(started) > 10*time.Second {
		t.Fatalf("a flood into TMPDIR was not stopped promptly: %v after %v", err, time.Since(started))
	}
}

func TestSweepRemovesTempFoldersACrashLeftBehind(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	stale := filepath.Join(root, jobTempPrefix+"abc")
	other := filepath.Join(root, "someone-else")
	for _, dir := range []string{filepath.Join(stale, "deep"), other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	SweepJobTemp()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("left %s: %v", stale, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("removed a folder that is not the agent's: %v", err)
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
		if err := os.WriteFile(filepath.Join(checkout, "cache.bin"), make([]byte, fill), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		for _, call := range commands.calls {
			if strings.HasPrefix(call.line, "git clean") {
				return call.line
			}
		}
		t.Fatal("no git clean")
		return ""
	}
	maxWorkspaceBytes = 1 << 20
	t.Cleanup(func() { maxWorkspaceBytes = 8 << 30 })
	if line := cleanLine(1 << 10); !strings.Contains(line, "-e target") {
		t.Fatalf("a small checkout lost its caches: %s", line)
	}
	if line := cleanLine(800 << 10); strings.Contains(line, "-e") {
		t.Fatalf("caches past half the limit were kept: %s", line)
	}
}
