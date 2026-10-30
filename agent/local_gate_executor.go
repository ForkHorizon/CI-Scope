package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type LocalGateExecutorConfig struct {
	GatesRoot         string
	GatesSHA          string
	GitHubCLIPath     string
	GateWorkspaceRoot string
	SandboxExecPath   string
	GitPath           string
	PythonPath        string
}

type LocalGateExecutor struct {
	config LocalGateExecutorConfig
	source LocalGateSourceProvider
}

func NewLocalGateExecutor(config LocalGateExecutorConfig, source LocalGateSourceProvider) (*LocalGateExecutor, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("local gate execution requires macOS")
	}
	if source == nil {
		return nil, errors.New("local gate source provider is required")
	}
	if err := validateLocalGateHost(config); err != nil {
		return nil, err
	}
	if config.GitPath == "" {
		config.GitPath, _ = exec.LookPath("git")
	}
	if config.PythonPath == "" {
		config.PythonPath, _ = exec.LookPath("python3")
	}
	if !absoluteCleanPath(config.GitPath) || !absoluteCleanPath(config.PythonPath) {
		return nil, errors.New("local gate Git and Python executables must be configured as absolute paths")
	}
	return &LocalGateExecutor{config: config, source: source}, nil
}

func validateLocalGateHost(config LocalGateExecutorConfig) error {
	if !absoluteCleanPath(config.GatesRoot) || !absoluteCleanPath(config.GitHubCLIPath) || !absoluteCleanPath(config.GateWorkspaceRoot) || !absoluteCleanPath(config.SandboxExecPath) {
		return errors.New("local gate host paths are incomplete")
	}
	if !fullCommitSHA.MatchString(config.GatesSHA) {
		return errors.New("local gate Gates SHA must be a full immutable commit SHA")
	}
	if !strings.HasPrefix(config.GateWorkspaceRoot, "/private/tmp/") {
		return errors.New("local gate workspace root must be inside /private/tmp")
	}
	if localGatePathContains(config.GatesRoot, config.GateWorkspaceRoot) || localGatePathContains(config.GateWorkspaceRoot, config.GatesRoot) {
		return errors.New("trusted Gates checkout and disposable job workspace must be separate")
	}
	for _, path := range []string{config.GitHubCLIPath, config.SandboxExecPath} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			return errors.New("configured local gate executable is unavailable")
		}
	}
	resolvedRoot, err := filepath.EvalSymlinks(config.GatesRoot)
	if err != nil || resolvedRoot != config.GatesRoot {
		return errors.New("trusted Gates root must not be a symlink")
	}
	if err := verifyTrustedGatesCheckout(config.GatesRoot, config.GatesSHA); err != nil {
		return err
	}
	if err := ensurePrivateWorkspaceRoot(config.GateWorkspaceRoot); err != nil {
		return err
	}
	return nil
}

func localGatePathContains(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	return err == nil && (relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))))
}

func verifyTrustedGatesCheckout(root, sha string) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return errors.New("Git is required to verify the pinned Gates checkout")
	}
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=/var/empty", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	head, err := outputGit(context.Background(), git, env, "-C", root, "rev-parse", "HEAD")
	if err != nil || !strings.EqualFold(strings.TrimSpace(head), sha) {
		return errors.New("trusted Gates checkout does not match CI_SCOPE_GATES_SHA")
	}
	status, err := outputGit(context.Background(), git, env, "-C", root, "status", "--porcelain", "--untracked-files=all")
	if err != nil || strings.TrimSpace(status) != "" {
		return errors.New("trusted Gates checkout must be clean before local execution")
	}
	if info, err := os.Stat(filepath.Join(root, "scripts", "run-checks.py")); err != nil || !info.Mode().IsRegular() {
		return errors.New("pinned Gates checkout has no regular run-checks.py executor")
	}
	return nil
}

func ensurePrivateWorkspaceRoot(root string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return errors.New("could not prepare local gate workspace root")
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return errors.New("local gate workspace root must be a private non-symlink directory")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errors.New("local gate workspace root must be canonical")
	}
	return nil
}

func (e *LocalGateExecutor) Execute(ctx context.Context, job LocalGateJob) LocalGateReport {
	if err := job.Validate(ServerMachineIdentity{MachineID: job.Lease.Owner.MachineID, SessionID: job.Lease.Owner.SessionID}, ServerFencingFields{SessionEpoch: job.Lease.Owner.SessionEpoch, FenceToken: job.Lease.Owner.FenceToken}, job.Lease.ID); err != nil {
		return localGateFailureReport("job", err.Error())
	}
	root, err := os.MkdirTemp(e.config.GateWorkspaceRoot, "ci-scope-job-")
	if err != nil {
		return localGateFailureReport("executor", "could not allocate private gate workspace")
	}
	defer os.RemoveAll(root)
	if err := os.Chmod(root, 0700); err != nil {
		return localGateFailureReport("executor", "could not secure private gate workspace")
	}
	workspace := filepath.Join(root, "workspace")
	baseRoot := filepath.Join(root, "base")
	gitRoot := filepath.Join(root, ".git")
	outputRoot := filepath.Join(root, "output")
	for _, directory := range []string{workspace, baseRoot, outputRoot, filepath.Join(root, "home"), filepath.Join(root, "tmp"), filepath.Join(root, "gomodcache"), filepath.Join(root, "gopath"), filepath.Join(root, "gocache"), gitRoot} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return localGateFailureReport("executor", "could not prepare private gate workspace")
		}
	}
	if err := e.fetchAndPrepare(ctx, job, root, workspace, baseRoot, gitRoot); err != nil {
		return localGateFailureReport("source", err.Error())
	}
	skippedChecks, err := prepareOfflineManifest(workspace)
	if err != nil {
		return localGateFailureReport("manifest", err.Error())
	}
	trustedPaths, err := trustedGateConfigPaths(workspace)
	if err != nil {
		return localGateFailureReport("manifest", err.Error())
	}
	profile, err := localGateSandboxProfile(root, e.config.GatesRoot, trustedPaths...)
	if err != nil {
		return localGateFailureReport("sandbox", err.Error())
	}
	if err := os.RemoveAll(baseRoot); err != nil {
		return localGateFailureReport("source", "trusted base staging could not be removed")
	}
	commandArgs := []string{
		"--root", workspace,
		"--config", filepath.Join(workspace, ".ci-scope-offline.json"),
		"--gates", e.config.GatesRoot,
		"--event", "pull_request",
		"--repository", job.Repository,
		"--run-id", job.ID,
		"--base", job.BaseSHA,
		"--head", job.HeadSHA,
		"--output", outputRoot,
	}
	env := sandboxEnvironment(root, e.config.GatesRoot, gitRoot, workspace, e.config.GatesSHA)
	runErr := runSandboxedWithProfile(ctx, e.config.SandboxExecPath, root, e.config.GatesRoot, e.config.PythonPath, append([]string{filepath.Join(e.config.GatesRoot, "scripts", "run-checks.py")}, commandArgs...), env, profile)
	if runErr != nil && (errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return localGateCancelledReport()
	}
	report := readLocalGateReport(outputRoot)
	if runErr != nil && report.Status == "passed" {
		return localGateFailureReport("executor", "sandboxed ci-gates execution failed")
	}
	return appendOfflineSkippedChecks(report, skippedChecks)
}

func (e *LocalGateExecutor) fetchAndPrepare(ctx context.Context, job LocalGateJob, root, workspace, baseRoot, gitRoot string) error {
	if !strings.EqualFold(job.Repository, job.HeadRepository) {
		return errors.New("fork pull requests are not eligible for local execution")
	}
	headArchive := filepath.Join(root, "head.tar.gz")
	if err := e.fetchArchiveTo(ctx, job.Repository, job.HeadSHA, headArchive); err != nil {
		return err
	}
	baseArchive := filepath.Join(root, "base.tar.gz")
	if err := e.fetchArchiveTo(ctx, job.Repository, job.BaseSHA, baseArchive); err != nil {
		return err
	}
	if err := extractArchiveFile(headArchive, workspace, true); err != nil {
		return err
	}
	if err := extractArchiveFile(baseArchive, baseRoot, true); err != nil {
		return err
	}
	if err := e.source.FetchGitHistory(ctx, job, gitRoot); err != nil {
		return errors.New("could not verify immutable PR base/head history")
	}
	if err := compareGitTree(ctx, e.config.GitPath, gitRoot, job.HeadSHA, workspace, filepath.Join(root, "head-verify")); err != nil {
		return errors.New("head archive does not match the admitted commit SHA")
	}
	if err := os.RemoveAll(filepath.Join(root, "head-verify")); err != nil {
		return errors.New("head archive verification workspace could not be removed")
	}
	if err := compareGitTree(ctx, e.config.GitPath, gitRoot, job.BaseSHA, baseRoot, filepath.Join(root, "base-verify")); err != nil {
		return errors.New("base archive does not match the admitted commit SHA")
	}
	if err := os.RemoveAll(filepath.Join(root, "base-verify")); err != nil {
		return errors.New("base archive verification workspace could not be removed")
	}
	if err := installBaseGatePolicy(baseRoot, workspace); err != nil {
		return err
	}
	_ = os.Remove(headArchive)
	_ = os.Remove(baseArchive)
	return nil
}

func (e *LocalGateExecutor) fetchArchiveTo(ctx context.Context, repository, sha, filename string) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("could not prepare source archive")
	}
	fetchErr := e.source.FetchArchive(ctx, repository, sha, file)
	closeErr := file.Close()
	if fetchErr != nil || closeErr != nil {
		return fmt.Errorf("could not fetch exact source archive for commit %s", sha)
	}
	return nil
}

func extractArchiveFile(filename, destination string, stripTop bool) error {
	file, err := os.Open(filename)
	if err != nil {
		return errors.New("source archive is unavailable")
	}
	defer file.Close()
	return extractGitHubArchive(file, destination, stripTop)
}

func compareGitTree(ctx context.Context, gitPath, gitRoot, sha, archiveRoot, extractRoot string) error {
	command := exec.CommandContext(ctx, gitPath, "--git-dir", gitRoot, "archive", "--format=tar", sha)
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=/var/empty", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	var data bytes.Buffer
	command.Stdout = &boundedWriter{writer: &data, limit: maxGateArchiveBytes}
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return errors.New("could not verify archive against Git object tree")
	}
	if err := os.MkdirAll(extractRoot, 0700); err != nil {
		return err
	}
	if err := extractTarStream(&data, extractRoot, false); err != nil {
		return err
	}
	archiveFiles, err := hashGateTree(archiveRoot)
	if err != nil {
		return err
	}
	gitFiles, err := hashGateTree(extractRoot)
	if err != nil || len(archiveFiles) != len(gitFiles) {
		return errors.New("archive and commit tree differ")
	}
	for name, digest := range archiveFiles {
		if gitFiles[name] != digest {
			return errors.New("archive and commit tree differ")
		}
	}
	return nil
}

func extractTarStream(src io.Reader, destination string, stripTop bool) error {
	return extractTar(src, destination, stripTop)
}

func extractTar(reader io.Reader, destination string, stripTop bool) error {
	tarReader := tar.NewReader(reader)
	seen := make(map[string]struct{})
	var total int64
	entries := 0
	top := ""
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("source archive is malformed")
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			if header.Name != "pax_global_header" || header.Size < 0 || header.Size > 64*1024 {
				return errors.New("source archive has unsafe global metadata")
			}
			if _, err := io.CopyN(io.Discard, tarReader, header.Size); err != nil {
				return errors.New("source archive metadata is truncated")
			}
			continue
		}
		name := strings.TrimSuffix(header.Name, "/")
		if stripTop {
			parts := strings.Split(name, "/")
			if len(parts) == 1 && header.Typeflag == tar.TypeDir {
				if top != "" && top != parts[0] {
					return errors.New("source archive has an invalid root directory")
				}
				top = parts[0]
				continue
			}
			if len(parts) < 2 || (top != "" && top != parts[0]) {
				return errors.New("source archive has an invalid root directory")
			}
			top = parts[0]
			name = strings.Join(parts[1:], "/")
		}
		if name == "" {
			continue
		}
		entries++
		if entries > maxGateFiles {
			return errors.New("source archive exceeds entry limit")
		}
		if !safeRelativeGatePath(name) || filepath.IsAbs(name) || (header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA) {
			return errors.New("source archive contains an unsafe path or link")
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		rel, err := filepath.Rel(destination, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("source archive path escapes its workspace")
		}
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if header.Size < 0 || header.Size > maxGateFileBytes || total+header.Size > maxGateTotalBytes {
			return errors.New("source archive exceeds file or size limits")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("source archive contains duplicate paths")
		}
		seen[name] = struct{}{}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if header.Mode&0111 != 0 {
			mode = 0700
		}
		file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		written, copyErr := io.CopyN(file, tarReader, header.Size)
		closeErr := file.Close()
		if copyErr != nil || closeErr != nil || written != header.Size {
			return errors.New("source archive entry was truncated")
		}
		total += written
	}
	return nil
}

func hashGateTree(root string) (map[string]string, error) {
	result := make(map[string]string)
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == root {
			return nil
		}
		info, err := os.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("source tree contains a symlink")
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		mode := "0644"
		if info.Mode()&0111 != 0 {
			mode = "0755"
		}
		result[filepath.ToSlash(rel)] = mode + ":" + hex.EncodeToString(digest[:])
		return nil
	})
	return result, err
}

func appendOfflineSkippedChecks(report LocalGateReport, skipped []LocalGateCheck) LocalGateReport {
	report.Checks = append(report.Checks, skipped...)
	if len(skipped) > 0 && report.Status == "passed" {
		report.Summary += fmt.Sprintf("; %d optional check(s) skipped in offline mode", len(skipped))
	}
	if err := report.Validate(); err != nil {
		return localGateFailureReport("executor", "ci-gates report failed validation")
	}
	return report
}

type gateResultFile struct {
	Status string `json:"status"`
	Checks []struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Required *bool  `json:"required"`
		Detail   string `json:"detail"`
		Reason   string `json:"reason"`
	} `json:"checks"`
}

func readLocalGateReport(outputRoot string) LocalGateReport {
	rootInfo, err := os.Lstat(outputRoot)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return localGateFailureReport("executor", "ci-gates output directory is invalid")
	}
	filename := filepath.Join(outputRoot, "result.json")
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return localGateFailureReport("executor", "ci-gates did not produce a regular bounded result")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 64*1024 {
		return localGateFailureReport("executor", "ci-gates did not produce a bounded result")
	}
	data, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil || len(data) > 64*1024 {
		return localGateFailureReport("executor", "ci-gates result could not be read")
	}
	var result gateResultFile
	if err := json.Unmarshal(data, &result); err != nil || len(result.Checks) == 0 {
		return localGateFailureReport("executor", "ci-gates result is invalid")
	}
	report := LocalGateReport{Status: result.Status, CompletedAt: time.Now().UnixMilli()}
	for _, check := range result.Checks {
		status := check.Status
		if status != "passed" && status != "failed" && status != "skipped" && status != "cancelled" {
			status = "failed"
		}
		required := true
		if check.Required != nil {
			required = *check.Required
		}
		detail := sanitizeLocalGateText(check.Detail)
		if detail == "" {
			detail = sanitizeLocalGateText(check.Reason)
		}
		if detail == "" {
			detail = status
		}
		report.Checks = append(report.Checks, LocalGateCheck{ID: check.ID, Status: status, Required: required, Detail: detail})
	}
	if report.Status != "passed" {
		report.Status = "failed"
		report.Summary = "One or more required local gates failed"
	} else {
		report.Summary = "All required local gates passed"
	}
	if err := report.Validate(); err != nil {
		return localGateFailureReport("executor", "ci-gates report failed validation")
	}
	return report
}

func localGateFailureReport(id, detail string) LocalGateReport {
	return LocalGateReport{Status: "failed", Summary: "Local gate execution failed safely", CompletedAt: time.Now().UnixMilli(), Checks: []LocalGateCheck{{ID: id, Status: "failed", Required: true, Detail: sanitizeLocalGateText(detail)}}}
}

func localGateCancelledReport() LocalGateReport {
	return LocalGateReport{Status: "cancelled", Summary: "Local gate execution was cancelled", CompletedAt: time.Now().UnixMilli(), Checks: []LocalGateCheck{{ID: "executor", Status: "cancelled", Required: true, Detail: "execution cancelled"}}}
}

func sanitizeLocalGateText(value string) string {
	value = strings.TrimSpace(value)
	value = localGateSecretPattern.ReplaceAllString(value, "[REDACTED]")
	value = localGatePathPattern.ReplaceAllString(value, "[REDACTED_PATH]")
	if len(value) > 500 {
		value = value[:500]
	}
	return value
}

var localGateSecretPattern = regexp.MustCompile(`(?i)(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}|(?:token|secret|password|passwd|credential|api[_-]?key|private[_-]?key)\s*[:=]\s*[^\s,;]+|\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16})\b|https?://[^/\s:@]+:[^@\s]+@`)
var localGatePathPattern = regexp.MustCompile(`(?i)(?:file://)?/(?:Users|private|tmp|opt|var)/[^\s,;]+`)

func runSandboxedWithProfile(ctx context.Context, sandboxPath, jobRoot, gatesRoot, executable string, args, env []string, profile string) error {
	if runtime.GOOS != "darwin" || !filepath.IsAbs(sandboxPath) || !filepath.IsAbs(executable) {
		return errors.New("local gate sandbox is unavailable")
	}
	command := exec.CommandContext(ctx, sandboxPath, "-p", profile, executable)
	command.Args = append(command.Args, args...)
	command.Dir = jobRoot
	command.Env = env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.WaitDelay = 2 * time.Second
	command.Stdout, command.Stderr = io.Discard, io.Discard
	err := command.Run()
	if command.Process != nil {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		return errors.New("sandboxed local gate command failed")
	}
	return nil
}
