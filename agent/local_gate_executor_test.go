package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakeLocalGateSource struct{ repository string }

func (f fakeLocalGateSource) FetchArchive(_ context.Context, _, sha string, dst io.Writer) error {
	command := exec.Command("git", "-C", f.repository, "archive", "--format=tar", "--prefix=fixture/", sha)
	data, err := command.Output()
	if err != nil {
		return err
	}
	compressed := gzip.NewWriter(dst)
	if _, err := compressed.Write(data); err != nil {
		return err
	}
	return compressed.Close()
}

func (f fakeLocalGateSource) FetchGitHistory(_ context.Context, _ LocalGateJob, destination string) error {
	command := exec.Command("git", "clone", "--bare", "--quiet", f.repository, destination)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	return command.Run()
}

func TestLocalGateExecutorUsesBaseManifestAndPinnedGatesInSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox probe")
	}
	testRoot, workspaceRoot := privateGateTestRoots(t)
	sourceRepo := filepath.Join(testRoot, "source")
	if err := os.Mkdir(sourceRepo, 0700); err != nil {
		t.Fatal(err)
	}
	baseManifest := `{"version":1,"checks":[{"id":"python-tests","type":"python-tests","config":"gate-policy.json"},{"id":"ai-review","type":"slop-review"}]}`
	writeGateFile(t, sourceRepo, ".ci-scope.json", baseManifest)
	writeGateFile(t, sourceRepo, "gate-policy.json", `{"source":"base"}`)
	writeGateFile(t, sourceRepo, ".slop-review.json", `{"model":"local"}`)
	writeGateFile(t, sourceRepo, "README.md", "base source\n")
	initGateGitRepo(t, sourceRepo)
	baseSHA := gateGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	writeGateFile(t, sourceRepo, ".ci-scope.json", `{"version":1,"checks":[{"id":"slop","type":"slop-review"}]}`)
	writeGateFile(t, sourceRepo, "gate-policy.json", `{"source":"head"}`)
	writeGateFile(t, sourceRepo, "README.md", "candidate source\n")
	gateGitRun(t, sourceRepo, "add", "-A")
	gateGitRun(t, sourceRepo, "commit", "-m", "candidate")
	headSHA := gateGitOutput(t, sourceRepo, "rev-parse", "HEAD")

	gatesRoot := filepath.Join(testRoot, "gates")
	if err := os.Mkdir(gatesRoot, 0700); err != nil {
		t.Fatal(err)
	}
	writeGateFile(t, gatesRoot, "scripts/run-checks.py", fakeRunChecksScript)
	initGateGitRepo(t, gatesRoot)
	gatesSHA := gateGitOutput(t, gatesRoot, "rev-parse", "HEAD")

	config := LocalGateExecutorConfig{
		GatesRoot: gatesRoot, GatesSHA: gatesSHA, GitHubCLIPath: "/usr/bin/true",
		GateWorkspaceRoot: workspaceRoot, SandboxExecPath: "/usr/bin/sandbox-exec",
	}
	executor, err := NewLocalGateExecutor(config, fakeLocalGateSource{repository: sourceRepo})
	if err != nil {
		t.Fatalf("new executor: %v", err)
	}
	job := LocalGateJob{
		ID: "fixture-job", Repository: "ForkHorizon/project", HeadRepository: "forkhorizon/PROJECT", PullRequest: 1,
		HeadSHA: headSHA, BaseSHA: baseSHA, HeadBranch: "change", BaseBranch: "main", Status: "claimed",
		Lease: LocalGateLease{ID: "lease", ExpiresAt: 4102444800000, Owner: LocalGateLeaseOwner{MachineID: "machine", SessionID: "session", SessionEpoch: 1, FenceToken: "fence"}},
	}
	report := executor.Execute(context.Background(), job)
	if report.Status != "passed" || len(report.Checks) != 2 || report.Checks[0].ID != "fixture" || report.Checks[1].ID != "ai-review" || report.Checks[1].Status != "skipped" {
		t.Fatalf("sandboxed fixture report = %+v", report)
	}
	if !strings.Contains(report.Checks[0].Detail, "base-config") {
		t.Fatalf("fixture did not observe trusted base config: %+v", report.Checks[0])
	}
}

func TestOfflineManifestRejectsRequiredSlopReview(t *testing.T) {
	root := t.TempDir()
	writeGateFile(t, root, ".ci-scope.json", `{"version":1,"checks":[{"id":"ai-review","type":"slop-review","required":true}]}`)
	if _, err := prepareOfflineManifest(root); err == nil || !strings.Contains(err.Error(), "required local AI check") {
		t.Fatalf("required offline slop-review error = %v", err)
	}
}

func TestLocalGateReportRejectsSymlinkedResult(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.json")
	if err := os.WriteFile(outside, []byte(`{"status":"passed","checks":[{"id":"secret","status":"passed","required":true,"detail":"sensitive"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(output, "result.json")); err != nil {
		t.Fatal(err)
	}
	report := readLocalGateReport(output)
	if report.Status != "failed" {
		t.Fatalf("symlinked result report = %+v", report)
	}
}

func TestSandboxEnvironmentDoesNotInheritHostCredentials(t *testing.T) {
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN", "CI_SCOPE_CREDENTIAL_PROOF", "CI_SCOPE_APP_PRIVATE_KEY", "SSH_AUTH_SOCK", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(key, "must-not-leak")
	}
	env := strings.Join(sandboxEnvironment("/private/tmp/job", "/opt/ci-gates", "/private/tmp/job/.git", "/private/tmp/job/workspace", strings.Repeat("a", 40)), "\n")
	for _, forbidden := range []string{"must-not-leak", "GH_TOKEN=", "GITHUB_TOKEN=", "CI_SCOPE_CREDENTIAL_PROOF=", "CI_SCOPE_APP_PRIVATE_KEY=", "SSH_AUTH_SOCK=", "AWS_SECRET_ACCESS_KEY="} {
		if strings.Contains(env, forbidden) {
			t.Fatalf("sandbox environment contains %q", forbidden)
		}
	}
}

const fakeRunChecksScript = `import json, pathlib, sys
def arg(name): return sys.argv[sys.argv.index(name) + 1]
root = pathlib.Path(arg("--root"))
manifest = json.loads((root / ".ci-scope-offline.json").read_text())
policy = json.loads((root / "gate-policy.json").read_text())
try:
    (root / ".ci-scope-offline.json").write_text("tampered")
    policy_protected = False
except OSError:
    policy_protected = True
passed = len(manifest["checks"]) == 1 and manifest["checks"][0]["type"] == "python-tests" and policy["source"] == "base" and policy_protected
out = pathlib.Path(arg("--output"))
(out / "result.json").write_text(json.dumps({"status":"passed" if passed else "failed", "checks":[{"id":"fixture", "status":"passed" if passed else "failed", "required":True, "detail":"base-config" if passed else "untrusted-config"}]}))
sys.exit(0 if passed else 1)
`

func TestLocalGateSandboxTrustedProbeBlocksNetworkAndHostFiles(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox probe")
	}
	testRoot, workspaceRoot := privateGateTestRoots(t)
	jobRoot := filepath.Join(workspaceRoot, "probe")
	if err := os.Mkdir(jobRoot, 0700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"tmp", "home", ".git"} {
		if err := os.Mkdir(filepath.Join(jobRoot, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	gatesRoot := filepath.Join(testRoot, "trusted-gates")
	if err := os.Mkdir(gatesRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gatesRoot, "probe.txt"), []byte("trusted"), 0400); err != nil {
		t.Fatal(err)
	}
	outsideWrite := filepath.Join(testRoot, "outside-write")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	probe := `import json,pathlib,socket,sys
root=pathlib.Path(sys.argv[1]); outside=pathlib.Path(sys.argv[2]); port=int(sys.argv[3]); gates=pathlib.Path(sys.argv[4])
def blocked(fn):
 try: fn(); return False
 except OSError: return True
home_blocked=blocked(lambda: list(pathlib.Path("/Users").iterdir()))
temp_blocked=blocked(lambda: outside.write_text("no"))
git_blocked=blocked(lambda: (root/".git"/"tamper").write_text("no"))
network_blocked=blocked(lambda: socket.create_connection(("127.0.0.1",port),timeout=1))
gates_read=(gates/"probe.txt").read_text()=="trusted"
(root/"probe.json").write_text(json.dumps([home_blocked,temp_blocked,git_blocked,network_blocked,gates_read]))
`
	args := []string{"-c", probe, jobRoot, outsideWrite, fmt.Sprint(port), gatesRoot}
	profile, err := localGateSandboxProfile(jobRoot, gatesRoot)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=/usr/bin:/bin:/opt/homebrew/bin", "HOME=" + filepath.Join(jobRoot, "home"), "TMPDIR=" + filepath.Join(jobRoot, "tmp"), "PYTHONDONTWRITEBYTECODE=1"}
	if err := runSandboxedWithProfile(context.Background(), "/usr/bin/sandbox-exec", jobRoot, gatesRoot, python, args, env, profile); err != nil {
		t.Fatalf("trusted sandbox probe: %v", err)
	}
	result, err := os.ReadFile(filepath.Join(jobRoot, "probe.json"))
	if err != nil {
		t.Fatal(err)
	}
	var flags []bool
	if err := json.Unmarshal(result, &flags); err != nil {
		t.Fatal(err)
	}
	if len(flags) != 5 || !flags[0] || !flags[1] || !flags[2] || !flags[3] || !flags[4] {
		t.Fatalf("sandbox boundary probe = %v; root %s", flags, testRoot)
	}
}

func TestLocalGateArchiveRejectsTraversalAndLinks(t *testing.T) {
	for _, header := range []*tar.Header{
		{Name: "repo/../../escape", Typeflag: tar.TypeReg, Mode: 0600, Size: 0},
		{Name: "repo/link", Typeflag: tar.TypeSymlink, Linkname: "../../outside", Mode: 0777},
	} {
		var buffer bytes.Buffer
		compressed := gzip.NewWriter(&buffer)
		writer := tar.NewWriter(compressed)
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		_ = writer.Close()
		_ = compressed.Close()
		if err := extractGitHubArchive(bytes.NewReader(buffer.Bytes()), t.TempDir(), true); err == nil {
			t.Fatalf("unsafe archive entry accepted: %+v", header)
		}
	}
}

func TestTrustedGatesPinRejectsDirtyAndMismatchedCheckout(t *testing.T) {
	root := t.TempDir()
	writeGateFile(t, root, "scripts/run-checks.py", "trusted\n")
	initGateGitRepo(t, root)
	sha := gateGitOutput(t, root, "rev-parse", "HEAD")
	if err := verifyTrustedGatesCheckout(root, sha); err != nil {
		t.Fatalf("clean matching pin rejected: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts/run-checks.py"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyTrustedGatesCheckout(root, sha); err == nil {
		t.Fatal("dirty Gates checkout accepted")
	}
	if err := verifyTrustedGatesCheckout(root, strings.Repeat("f", 40)); err == nil {
		t.Fatal("mismatched Gates SHA accepted")
	}
}

func privateGateTestRoots(t *testing.T) (string, string) {
	t.Helper()
	if err := os.MkdirAll("/private/tmp", 0700); err != nil {
		t.Skipf("private tmp unavailable: %v", err)
	}
	root, err := os.MkdirTemp("/private/tmp", "ci-scope-agent-test-")
	if err != nil {
		t.Skipf("private tmp unavailable: %v", err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	workspace := filepath.Join(root, "jobs")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	return root, workspace
}

func writeGateFile(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func initGateGitRepo(t *testing.T, root string) {
	t.Helper()
	gateGitRun(t, root, "init", "--quiet")
	gateGitRun(t, root, "config", "user.name", "CI Scope tests")
	gateGitRun(t, root, "config", "user.email", "ci-scope-tests@example.invalid")
	gateGitRun(t, root, "add", "-A")
	gateGitRun(t, root, "commit", "--quiet", "-m", "fixture")
}

func gateGitOutput(t *testing.T, root string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(output))
}

func gateGitRun(t *testing.T, root string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}

func TestLocalGateManifestCopyRejectsSymlinkedConfig(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeGateFile(t, base, ".ci-scope.json", `{"version":1,"checks":[{"id":"lint","type":"code-linter","config":"config.json"}]}`)
	if err := os.Symlink(".ci-scope.json", filepath.Join(base, "config.json")); err != nil {
		t.Fatal(err)
	}
	err := installBaseGatePolicy(base, head)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlinked trusted config was not rejected clearly: %v", err)
	}
}
