// Releases: a pushed v* tag is built on this Mac with the project's release command, and what the command writes to
// $CI_SCOPE_RELEASE_DIR is published as the GitHub release, with a short-lived token the server mints as the App.
package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	ReleaseClaimPath    = "/api/ci/v2/releases/claim"
	ReleaseTokenPath    = "/api/ci/v2/releases/token"
	ReleaseCompletePath = "/api/ci/v2/releases/complete"
	// Releases are rare; a tag waits at most this long for the agent to notice it.
	releaseIdleWait = 15 * time.Second
	// Well inside the server's two-hour lease, so the agent always reports before the server gives up on it.
	releaseRunLimit = 100 * time.Minute
	// RELEASE_LEASE_MS of CI-Scope-Web: after it the server fails a release nobody reported.
	releaseLease = 2 * time.Hour
)

// ReleaseJob is one pushed tag to build and publish.
type ReleaseJob struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	SHA        string `json:"sha"`
	Command    string `json:"command"`
}

// ReleaseClient talks to the server's release queue through the signed session transport.
type ReleaseClient struct{ server *SchedulerServerClient }

func NewReleaseClient(server *SchedulerServerClient) (*ReleaseClient, error) {
	if server == nil {
		return nil, errors.New("release client needs a scheduler server client")
	}
	return &ReleaseClient{server: server}, nil
}

func (c *ReleaseClient) Claim(ctx context.Context, leaseID string) (*ReleaseJob, error) {
	response, err := c.server.request(ctx, "release-claim."+leaseID, ReleaseClaimPath, map[string]any{"type": "releases.claim", "leaseId": leaseID})
	if err != nil {
		return nil, err
	}
	var result struct {
		Job *ReleaseJob `json:"job"`
	}
	return result.Job, decodeSchedulerPayload(response, &result)
}

func (c *ReleaseClient) Token(ctx context.Context, jobID, leaseID string) (string, error) {
	requestID, err := newSchedulerRequestID("release-token")
	if err != nil {
		return "", err
	}
	response, err := c.server.request(ctx, requestID, ReleaseTokenPath, map[string]any{"type": "releases.token", "jobId": jobID, "leaseId": leaseID})
	if err != nil {
		return "", err
	}
	// The token arrives in parts: one protocol string holds at most 256 characters.
	var result struct {
		Token     string   `json:"token"`
		TokenMore []string `json:"tokenMore"`
	}
	if err := decodeSchedulerPayload(response, &result); err != nil || result.Token == "" {
		return "", errors.New("the server gave no release token")
	}
	return result.Token + strings.Join(result.TokenMore, ""), nil
}

func (c *ReleaseClient) Complete(ctx context.Context, jobID, leaseID, status, summary string) error {
	_, err := c.server.request(ctx, "release-complete."+leaseID, ReleaseCompletePath, map[string]any{
		"type": "releases.complete", "jobId": jobID, "leaseId": leaseID, "status": status, "summary": summary,
	})
	return err
}

type releaseServer interface {
	Claim(ctx context.Context, leaseID string) (*ReleaseJob, error)
	Token(ctx context.Context, jobID, leaseID string) (string, error)
	Complete(ctx context.Context, jobID, leaseID, status, summary string) error
}

// publishFunc creates the GitHub release for tag with files, authenticated by token.
type publishFunc func(ctx context.Context, dir string, job ReleaseJob, token string, files []string) ([]byte, error)

// ReleaseWorker claims pushed tags one at a time and publishes them.
type ReleaseWorker struct {
	Server        releaseServer
	WorkspaceRoot string
	// MayClaim, when set, is asked right before every claim; on false (with the reason) no claim is sent.
	MayClaim func(ctx context.Context) (bool, string)
	// Pause, when set, stops a release build and holds back claims while the Mac may not work.
	Pause   *Pauser
	run     commandRunner
	publish publishFunc
	newID   func(prefix string) (string, error)
	// owed is the report of a stopped build that did not reach the server.
	owed *stoppedRelease
}

func NewReleaseWorker(server releaseServer, workspaceRoot string) *ReleaseWorker {
	return &ReleaseWorker{Server: server, WorkspaceRoot: workspaceRoot, run: execCommand, publish: ghPublish, newID: newSchedulerRequestID}
}

// Loop processes releases until ctx ends.
func (w *ReleaseWorker) Loop(ctx context.Context) {
	retry := time.Duration(0)
	for w.Pause.waitWork(ctx) {
		turn := w.Pause.currentTurn()
		w.payOwed(ctx)
		found, err := w.RunOnce(ctx)
		wait := releaseIdleWait
		switch {
		case errors.Is(err, errJobReturned):
			retry = 0
		case err != nil:
			if !w.Pause.Quiet() {
				log.Printf("release worker: %v", err)
			}
			retry = nextRetryWait(retry)
			wait = retry
		case found:
			retry, wait = 0, 0
		default:
			retry = 0
		}
		if w.Pause.rest(ctx, wait, turn) {
			retry = 0
		}
	}
}

// RunOnce claims and publishes at most one release; it reports whether one was found.
func (w *ReleaseWorker) RunOnce(ctx context.Context) (bool, error) {
	leaseID, err := w.newID("release-lease")
	if err != nil {
		return false, err
	}
	if w.MayClaim != nil {
		if may, _ := w.MayClaim(ctx); !may {
			return false, nil
		}
	}
	claim, ok := w.Pause.beginClaim(ctx)
	if !ok {
		return false, nil
	}
	job, err := w.Server.Claim(claim.ctx, leaseID)
	claim.failed = err != nil
	active := claim.end(err == nil && job != nil, true)
	defer active.end()
	if err != nil || job == nil {
		return false, err
	}
	active.id = job.ID
	if paused := active.pausedRun(); paused != nil {
		return true, w.reportStopped(ctx, stoppedRelease{job.ID, leaseID, paused, time.Now()})
	}
	log.Printf("release worker: building %s %s", job.Repository, job.Tag)
	runCtx, cancel := context.WithTimeout(active.ctx, releaseRunLimit)
	summary, runErr := w.release(runCtx, *job, leaseID)
	paused, stopped := errors.AsType[*pausedRun](context.Cause(runCtx))
	cancel()
	if runErr != nil && stopped {
		return true, w.reportStopped(ctx, stoppedRelease{job.ID, leaseID, paused, time.Now()})
	}
	status := "succeeded"
	if runErr != nil {
		status, summary = "failed", clipEnds(runErr.Error(), localGateMaxSummary)
	}
	log.Printf("release worker: %s %s %s", job.Repository, job.Tag, status)
	// A stopping agent still reports, so the release does not sit "building" until the lease runs out.
	completeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), localGateCompleteWait)
	defer done()
	return true, w.Server.Complete(completeCtx, job.ID, leaseID, status, summary)
}

func (w *ReleaseWorker) release(ctx context.Context, job ReleaseJob, leaseID string) (string, error) {
	dir, err := w.checkout(ctx, job)
	if err != nil {
		return "", err
	}
	out, err := os.MkdirTemp(jobTempRoot, jobTempPrefix+"release-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.RemoveAll(out); err != nil {
			log.Printf("release worker: could not remove %s: %v", out, err)
		}
	}()
	// env sets the two release variables on top of the gate environment; bash runs the command as the owner wrote it.
	output, err := w.run(ctx, dir, "env", "CI_SCOPE_RELEASE_TAG="+job.Tag, "CI_SCOPE_RELEASE_DIR="+out, "bash", "-c", job.Command)
	if err != nil {
		return "", fmt.Errorf("release command failed: %s", lastLines(output, err))
	}
	files, err := releaseFiles(out)
	if err != nil || len(files) == 0 {
		return "Release command passed; it wrote no files to $CI_SCOPE_RELEASE_DIR, so nothing was published", err
	}
	token, err := w.Server.Token(ctx, job.ID, leaseID)
	if err != nil {
		return "", fmt.Errorf("no publish token: %w", err)
	}
	if output, err := w.publish(ctx, dir, job, token, files); err != nil {
		return "", fmt.Errorf("publishing failed: %s", lastLines(output, err))
	}
	return fmt.Sprintf("Published %d files to release %s", len(files), job.Tag), nil
}

// checkout puts the tagged commit in a release checkout of its own, apart from the pull request checkouts.
func (w *ReleaseWorker) checkout(ctx context.Context, job ReleaseJob) (string, error) {
	if !validRepository(job.Repository) || !validCommit(job.SHA) || !validTag(job.Tag) {
		return "", fmt.Errorf("release %s has an invalid repository, commit or tag", job.ID)
	}
	dir := filepath.Join(w.WorkspaceRoot, "releases", strings.ReplaceAll(job.Repository, "/", "__"))
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		if out, err := w.run(ctx, dir, "git", "clone", "--no-checkout", "https://github.com/"+job.Repository+".git", "."); err != nil {
			dropGitDir(dir)
			return "", fmt.Errorf("clone failed: %s", clip(string(out), 200))
		}
	}
	dropGitLocks(ctx, dir)
	ref := "refs/tags/" + job.Tag
	if out, err := w.run(ctx, dir, "git", "fetch", "--quiet", "--force", "origin", "+"+ref+":"+ref); err != nil {
		return "", fmt.Errorf("git fetch failed: %s", clip(string(out), 200))
	}
	// The tag must still point where it did when it was pushed: a moved tag is not what the server queued.
	if out, err := w.run(ctx, dir, "git", "rev-parse", ref+"^{commit}"); err != nil || strings.TrimSpace(string(out)) != job.SHA {
		return "", fmt.Errorf("tag %s no longer points to %s", job.Tag, shortSHA(job.SHA))
	}
	for _, step := range [][]string{{"checkout", "--quiet", "--detach", "--force", job.SHA}, cleanArguments(LocalGateJob{Repository: job.Repository, HeadRepository: job.Repository})} {
		if out, err := w.run(ctx, dir, "git", step...); err != nil {
			return "", fmt.Errorf("git %s failed: %s", step[0], clip(string(out), 200))
		}
	}
	if err := trimCaches(ctx, w.run, dir); err != nil {
		return "", fmt.Errorf("git clean failed: %w", err)
	}
	return dir, nil
}

// releaseFiles are the regular files the command left at the top of dir, in name order.
func releaseFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	return files, nil
}

// ghPublish creates the release with the GitHub CLI; the token goes in its environment only, never on a command line.
// A tag pushed again after a half-finished release already has one, so the files are uploaded over it instead.
func ghPublish(ctx context.Context, dir string, job ReleaseJob, token string, files []string) ([]byte, error) {
	gh := func(arguments ...string) ([]byte, error) {
		path, err := LookGatePath("gh")
		if err != nil {
			return nil, errors.New("gh (GitHub CLI) is not installed")
		}
		command := exec.CommandContext(ctx, path, arguments...)
		command.Dir = dir
		command.Env = append(gateEnvironment(), "GH_TOKEN="+token, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
		var output bytes.Buffer
		command.Stdout, command.Stderr = &output, &output
		err = runStoppable(ctx, command)
		return output.Bytes(), err
	}
	output, err := gh(append([]string{"release", "create", job.Tag, "--repo", job.Repository, "--verify-tag", "--generate-notes", "--title", job.Tag}, files...)...)
	if err != nil && strings.Contains(string(output), "already exists") {
		return gh(append([]string{"release", "upload", job.Tag, "--repo", job.Repository, "--clobber"}, files...)...)
	}
	return output, err
}

// lastLines is the end of a failed command's output, where the cause is.
func lastLines(output []byte, err error) string {
	text := strings.TrimSpace(string(output))
	if text == "" {
		return err.Error()
	}
	return clipEnds(text, 200)
}

func validTag(tag string) bool {
	return strings.HasPrefix(tag, "v") && len(tag) <= 100 && safeSlug(tag)
}
