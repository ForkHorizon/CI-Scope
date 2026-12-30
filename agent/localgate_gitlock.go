// Repairs what a git command killed halfway leaves in a checkout, so that the next run can use it.
package agent

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Variables so that tests can change them: how long a live git command is waited for, and how long the list of them
// may take.
var (
	gitLockWait   = 10 * time.Second
	gitUsersLimit = 10 * time.Second
)

const gitLockLook = 200 * time.Millisecond

// dropGitLocks removes stale lock files; git refuses to work beside one. The caller holds the checkout, so the agent
// itself runs no git command there. A maintenance that an earlier git fetch left running in the background may still,
// and holds packed-refs.lock for a moment: a lock is removed only when no git process works in the checkout, and stays
// when that cannot be told.
func dropGitLocks(ctx context.Context, dir string) {
	if len(gitLocks(dir)) == 0 {
		return
	}
	for deadline := time.Now().Add(gitLockWait); ; {
		used, err := gitWorksIn(ctx, dir)
		if err == nil && !used {
			break
		}
		if err != nil || ctx.Err() != nil || time.Now().After(deadline) {
			log.Printf("git locks in %s are left alone: a git process works there: %v, error: %v", dir, used, err)
			return
		}
		time.Sleep(gitLockLook)
	}
	// Read again: the process waited for has removed its own.
	for _, path := range gitLocks(dir) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("could not remove %s: %v", path, err)
		}
	}
}

func gitLocks(dir string) []string {
	root := filepath.Join(dir, ".git")
	var locks []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil // a checkout that cannot be read fails in git, with a better message
		case entry.IsDir() && path != root && filepath.Dir(path) == root && entry.Name() != "refs":
			return fs.SkipDir // only the top and refs hold locks; objects is large
		case !entry.IsDir() && strings.HasSuffix(entry.Name(), ".lock"):
			locks = append(locks, path)
		}
		return nil
	})
	return locks
}

// gitWorksIn says whether a git process has its working directory in dir. The open files would not do: git closes
// packed-refs.lock while it still holds it.
func gitWorksIn(ctx context.Context, dir string) (bool, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitUsersLimit)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-w", "-a", "-c", "git", "-d", "cwd", "-Fn").Output()
	// lsof exits with 1 when it finds none.
	if exit, ok := errors.AsType[*exec.ExitError](err); err != nil && (!ok || exit.ExitCode() != 1 || len(exit.Stderr) > 0) {
		return false, err
	}
	for _, line := range strings.Split(string(output), "\n") {
		if cwd, ok := strings.CutPrefix(line, "n"); ok && (cwd == real || strings.HasPrefix(cwd, real+"/")) {
			return true, nil
		}
	}
	return false, nil
}

// dropGitDir removes a clone that did not finish: with its .git folder it would pass for a whole one.
func dropGitDir(dir string) { removeTree(filepath.Join(dir, ".git")) }
