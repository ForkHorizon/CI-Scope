// Tests for the release worker: claim, build in a real git checkout, publish with the server's token, report.
package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forkhorizon/ci-scope/agent/protocol"
)

type fakeReleaseServer struct {
	job              *ReleaseJob
	tokens           int
	status, summary  string
	completedLeaseID string
}

func (s *fakeReleaseServer) Claim(context.Context, string) (*ReleaseJob, error) {
	job := s.job
	s.job = nil
	return job, nil
}
func (s *fakeReleaseServer) Token(context.Context, string, string) (string, error) {
	s.tokens++
	return "ghs_secret", nil
}
func (s *fakeReleaseServer) Complete(_ context.Context, _, leaseID, status, summary string) error {
	s.completedLeaseID, s.status, s.summary = leaseID, status, summary
	return nil
}

// releaseRepo makes a local repository with tag v1.0.0 and returns its path and the tagged commit.
func releaseRepo(t *testing.T) (string, string) {
	t.Helper()
	origin := t.TempDir()
	git := func(arguments ...string) string {
		command := exec.Command("git", arguments...)
		command.Dir = origin
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", arguments, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(origin, "VERSION"), []byte("1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "VERSION")
	git("commit", "-q", "-m", "one")
	git("tag", "-a", "v1.0.0", "-m", "release")
	return origin, git("rev-parse", "HEAD")
}

// releaseWorker runs real commands, but clones the local origin instead of github.com.
func releaseWorker(t *testing.T, server *fakeReleaseServer, origin string, published *[]string) *ReleaseWorker {
	worker := NewReleaseWorker(server, t.TempDir())
	worker.run = func(ctx context.Context, dir, name string, arguments ...string) ([]byte, error) {
		if name == "git" && arguments[0] == "clone" {
			arguments = []string{"clone", "--no-checkout", origin, "."}
		}
		return execCommand(ctx, dir, name, arguments...)
	}
	worker.publish = func(_ context.Context, _ string, job ReleaseJob, token string, files []string) ([]byte, error) {
		if token != "ghs_secret" || job.Tag != "v1.0.0" {
			t.Fatalf("published with token %q, tag %q", token, job.Tag)
		}
		for _, file := range files {
			*published = append(*published, filepath.Base(file))
		}
		return nil, nil
	}
	return worker
}

func TestReleasePublishesWhatTheCommandWrites(t *testing.T) {
	origin, sha := releaseRepo(t)
	server := &fakeReleaseServer{job: &ReleaseJob{ID: "job-1", Repository: "ForkHorizon/Example", Tag: "v1.0.0", SHA: sha,
		Command: `test "$CI_SCOPE_RELEASE_TAG" = "v$(cat VERSION)" && echo built > "$CI_SCOPE_RELEASE_DIR/app.zip" && mkdir "$CI_SCOPE_RELEASE_DIR/skipped-dir"`}}
	var published []string
	found, err := releaseWorker(t, server, origin, &published).RunOnce(context.Background())
	if !found || err != nil || server.status != "succeeded" {
		t.Fatalf("found=%v err=%v status=%s summary=%s", found, err, server.status, server.summary)
	}
	if strings.Join(published, ",") != "app.zip" || server.tokens != 1 || !strings.HasPrefix(server.completedLeaseID, "release-lease.") {
		t.Fatalf("published %v with %d tokens, lease %q", published, server.tokens, server.completedLeaseID)
	}
	if strings.Contains(server.summary, "ghs_") {
		t.Fatal("the token leaked into the report")
	}
}

func TestReleaseRefusesAMovedTagAndReportsFailures(t *testing.T) {
	origin, sha := releaseRepo(t)
	cases := map[string]ReleaseJob{
		"no longer points": {ID: "j", Repository: "ForkHorizon/Example", Tag: "v1.0.0", SHA: strings.Repeat("0", 40), Command: "true"},
		"boom":             {ID: "j", Repository: "ForkHorizon/Example", Tag: "v1.0.0", SHA: sha, Command: "echo boom; exit 3"},
		"invalid":          {ID: "j", Repository: "ForkHorizon/Example", Tag: "v1;rm", SHA: sha, Command: "true"},
	}
	for want, job := range cases {
		server := &fakeReleaseServer{job: &job}
		var published []string
		if _, err := releaseWorker(t, server, origin, &published).RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if server.status != "failed" || !strings.Contains(server.summary, want) || server.tokens != 0 || len(published) != 0 {
			t.Fatalf("%s: status=%s summary=%q tokens=%d published=%v", want, server.status, server.summary, server.tokens, published)
		}
	}
}

func TestReleaseWithoutFilesPublishesNothing(t *testing.T) {
	origin, sha := releaseRepo(t)
	server := &fakeReleaseServer{job: &ReleaseJob{ID: "j", Repository: "ForkHorizon/Example", Tag: "v1.0.0", SHA: sha, Command: "true"}}
	var published []string
	if _, err := releaseWorker(t, server, origin, &published).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if server.status != "succeeded" || server.tokens != 0 || !strings.Contains(server.summary, "nothing was published") {
		t.Fatalf("status=%s tokens=%d summary=%q", server.status, server.tokens, server.summary)
	}
}

func TestReleaseClientPayloads(t *testing.T) {
	plane := &schedulerEnvelopeTestPlane{response: protocol.ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{"type": "releases.token", "token": "ghs_x"})}}
	client, err := NewReleaseClient(newSchedulerTestServerClient(t, plane))
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(context.Background(), "job-1", "lease-1")
	var payload map[string]any
	if decodeErr := json.Unmarshal(plane.request.Payload, &payload); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if err != nil || token != "ghs_x" || payload["type"] != "releases.token" || payload["jobId"] != "job-1" || len(payload) != 3 {
		t.Fatalf("token=%q err=%v payload=%v", token, err, payload)
	}
}
