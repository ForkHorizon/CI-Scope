// Moves the one ci-gates checkout all jobs share to its pinned commit, in a way that survives being stopped halfway.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// syncMarker is a file in .git of the ci-gates checkout that holds the commit a checkout is moving to. It is written
// only when the checkout was clean and removed when the move is complete. So while it is there, whatever differs from
// a commit was written by that move and may be overwritten; without it nothing is ever forced.
const syncMarker = "ci-scope-sync"

// gatesMoveLimit is how long a move may go on after its job was stopped. A variable so that tests can shrink it.
var gatesMoveLimit = 5 * time.Second

// syncGates moves the pinned ci-gates checkout to GatesSHA and confirms it landed there.
func (r *GateScriptRunner) syncGates(ctx context.Context) (string, error) {
	status, err := r.run(ctx, r.GatesRoot, "git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "git status: " + string(status), err
	}
	if changed := strings.TrimSpace(string(status)); changed != "" {
		return "it has local changes: " + changed, errors.New("not synced")
	}
	if out, err := r.run(ctx, r.GatesRoot, "git", "fetch", "--quiet", "origin", r.GatesSHA); err != nil {
		return "git fetch: " + string(out), err
	}
	if out, err := r.moveGates(ctx, r.GatesSHA); err != nil {
		return "git checkout: " + out, err
	}
	head, err := r.run(ctx, r.GatesRoot, "git", "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != r.GatesSHA {
		return "checkout did not land on the pinned commit", errors.New("not synced")
	}
	return "", nil
}

// finishGatesMove completes a move that a crash or a kill cut short. It goes to the commit of that move, also when the
// pin is another one by now: only then are the files it had already added tracked and not left over.
func (r *GateScriptRunner) finishGatesMove(ctx context.Context) error {
	marker := filepath.Join(r.GatesRoot, ".git", syncMarker)
	data, err := os.ReadFile(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	target := strings.TrimSpace(string(data))
	if err == nil && !validCommit(target) {
		// Cut short while the marker was written, before any file was touched.
		return os.Remove(marker)
	}
	out := ""
	if err == nil {
		out, err = r.moveGates(ctx, target, "--force")
	}
	if err != nil {
		return &environmentError{fmt.Sprintf("ci-gates in %s was left halfway to %s, and finishing that failed: %s", r.GatesRoot, shortSHA(target), clip(out+" "+err.Error(), 120))}
	}
	return nil
}

// moveGates checks sha out. The end of ctx does not stop it before gatesMoveLimit: git killed here leaves files of two
// commits, and a move normally takes less than a second.
func (r *GateScriptRunner) moveGates(ctx context.Context, sha string, options ...string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	dropGitLocks(ctx, r.GatesRoot)
	marker := filepath.Join(r.GatesRoot, ".git", syncMarker)
	if err := writeSynced(marker, sha+"\n"); err != nil {
		return "", err
	}
	// Without the job a pause does not reach the command.
	moving, stop := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), activeJobKey{}, (*activeJob)(nil)))
	defer stop()
	limit := gatesMoveLimit
	defer context.AfterFunc(ctx, func() { time.AfterFunc(limit, stop) })()
	out, err := r.run(moving, r.GatesRoot, "git", append(append([]string{"checkout", "--quiet"}, options...), "--detach", sha)...)
	if job := activeJobFrom(ctx); job != nil {
		if paused := job.pausedRun(); paused != nil {
			paused.record(0, 0)
		}
	}
	if err != nil {
		return string(out), err
	}
	return "", os.Remove(marker)
}

// writeSynced writes a small file that is on the disk before the call returns.
func writeSynced(path, text string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Sync(), file.Close())
}
