package agent

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxGateArchiveBytes  = 512 << 20
	maxGateFiles         = 100000
	maxGateFileBytes     = 256 << 20
	maxGateTotalBytes    = 1 << 30
	maxGateManifestBytes = 1 << 20
)

type LocalGateSourceProvider interface {
	FetchArchive(context.Context, string, string, io.Writer) error
	FetchGitHistory(context.Context, LocalGateJob, string) error
}

type GitHubCLISourceProvider struct {
	CLIPath string
	GitPath string
}

func (p GitHubCLISourceProvider) FetchArchive(ctx context.Context, repository, sha string, dst io.Writer) error {
	if !repositorySlug.MatchString(repository) || !fullCommitSHA.MatchString(sha) {
		return errors.New("invalid repository archive request")
	}
	cmd := exec.CommandContext(ctx, p.CLIPath, "api", "--header", "Accept: application/vnd.github+json", "repos/"+repository+"/tarball/"+sha)
	cmd.Env = trustedGitHubEnvironment()
	cmd.Stdout = &boundedWriter{writer: dst, limit: maxGateArchiveBytes}
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("GitHub source archive fetch failed for commit %s", sha)
	}
	return nil
}

func (p GitHubCLISourceProvider) FetchGitHistory(ctx context.Context, job LocalGateJob, gitRoot string) error {
	if p.GitPath == "" {
		return errors.New("Git executable is unavailable")
	}
	if !repositorySlug.MatchString(job.Repository) || !fullCommitSHA.MatchString(job.BaseSHA) || !fullCommitSHA.MatchString(job.HeadSHA) || !safeGitBranch.MatchString(job.BaseBranch) {
		return errors.New("invalid Git history request")
	}
	if err := os.MkdirAll(gitRoot, 0700); err != nil {
		return err
	}
	env := githubGitEnvironment(p.CLIPath)
	if err := runGit(ctx, p.GitPath, env, "init", "--quiet", "--bare", gitRoot); err != nil {
		return errors.New("could not initialize private gate history")
	}
	remote := "https://github.com/" + job.Repository + ".git"
	if err := runGit(ctx, p.GitPath, env, "--git-dir", gitRoot, "remote", "add", "origin", remote); err != nil {
		return errors.New("could not configure trusted source remote")
	}
	refspecs := []string{
		"+refs/pull/" + fmt.Sprint(job.PullRequest) + "/head:refs/ci/head",
		"+refs/heads/" + job.BaseBranch + ":refs/ci/base-branch",
	}
	args := []string{"--git-dir", gitRoot, "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "origin"}
	args = append(args, refspecs...)
	if err := runGit(ctx, p.GitPath, env, args...); err != nil {
		return errors.New("could not fetch exact pull request source history")
	}
	if output, err := outputGit(ctx, p.GitPath, env, "--git-dir", gitRoot, "rev-parse", "refs/ci/head"); err != nil || !strings.EqualFold(strings.TrimSpace(output), job.HeadSHA) {
		return errors.New("pull request source changed after queue admission")
	}
	if _, err := outputGit(ctx, p.GitPath, env, "--git-dir", gitRoot, "cat-file", "-e", job.BaseSHA+"^{commit}"); err != nil {
		return errors.New("base commit is not present in trusted source history")
	}
	if _, err := outputGit(ctx, p.GitPath, env, "--git-dir", gitRoot, "cat-file", "-e", job.HeadSHA+"^{commit}"); err != nil {
		return errors.New("head commit is not present in trusted source history")
	}
	return nil
}

func trustedGitHubEnvironment() []string {
	return []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin", "HOME=" + hostHome(), "LANG=en_US.UTF-8", "GH_PROMPT_DISABLED=1"}
}

func githubGitEnvironment(ghPath string) []string {
	env := trustedGitHubEnvironment()
	env[0] = "PATH=" + filepath.Dir(ghPath) + ":/usr/bin:/bin:/usr/sbin:/sbin"
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=!gh auth git-credential")
	return env
}

func hostHome() string {
	value, err := os.UserHomeDir()
	if err != nil {
		return "/var/empty"
	}
	return value
}

func runGit(ctx context.Context, gitPath string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, gitPath, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	return cmd.Run()
}

func outputGit(ctx context.Context, gitPath string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, gitPath, args...)
	cmd.Env = env
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(output), nil
}

type boundedWriter struct {
	writer io.Writer
	limit  int64
	size   int64
}

func (w *boundedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.limit-w.size {
		return 0, errors.New("source archive exceeds size limit")
	}
	n, err := w.writer.Write(data)
	w.size += int64(n)
	return n, err
}

var safeGitBranch = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

type gateManifest struct {
	Version int                 `json:"version"`
	Checks  []gateManifestCheck `json:"checks"`
}

type gateManifestCheck struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Config   string `json:"config"`
	Required *bool  `json:"required"`
}

func installBaseGatePolicy(baseRoot, headRoot string) error {
	manifestPath := filepath.Join(baseRoot, ".ci-scope.json")
	data, err := readGatePolicyFile(manifestPath, maxGateManifestBytes)
	if err != nil {
		return errors.New("trusted base commit has no bounded regular .ci-scope.json")
	}
	var manifest gateManifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Version != 1 || len(manifest.Checks) == 0 {
		return errors.New("trusted base manifest is invalid")
	}
	paths := map[string]struct{}{".ci-scope.json": {}}
	defaults := map[string]string{
		"code-linter": ".code-linter.json", "swift-quality": ".swift-quality-gate.json", "swift-compile": ".swift-compile-gate.json", "slop-review": ".slop-review.json",
	}
	for _, check := range manifest.Checks {
		config := check.Config
		if config == "" {
			config = defaults[check.Type]
		}
		if config == "" {
			continue
		}
		if !safeRelativeGatePath(config) {
			return errors.New("trusted manifest references an unsafe config path")
		}
		paths[config] = struct{}{}
	}
	for name := range paths {
		if err := copyTrustedFile(baseRoot, headRoot, name); err != nil {
			return err
		}
	}
	return nil
}

func trustedGateConfigPaths(root string) ([]string, error) {
	data, err := readGatePolicyFile(filepath.Join(root, ".ci-scope.json"), maxGateManifestBytes)
	if err != nil {
		return nil, errors.New("trusted base manifest is unavailable")
	}
	var manifest gateManifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Version != 1 || len(manifest.Checks) == 0 {
		return nil, errors.New("trusted base manifest is invalid")
	}
	paths := map[string]struct{}{".ci-scope.json": {}}
	if _, err := os.Lstat(filepath.Join(root, ".ci-scope-offline.json")); err == nil {
		paths[".ci-scope-offline.json"] = struct{}{}
	}
	defaults := map[string]string{"code-linter": ".code-linter.json", "swift-quality": ".swift-quality-gate.json", "swift-compile": ".swift-compile-gate.json", "slop-review": ".slop-review.json"}
	for _, check := range manifest.Checks {
		name := check.Config
		if name == "" {
			name = defaults[check.Type]
		}
		if name != "" {
			if !safeRelativeGatePath(name) {
				return nil, errors.New("trusted manifest references an unsafe config path")
			}
			paths[name] = struct{}{}
		}
	}
	result := make([]string, 0, len(paths))
	for name := range paths {
		_, err := readGatePolicyFile(filepath.Join(root, filepath.FromSlash(name)), maxGateFileBytes)
		if err != nil {
			return nil, errors.New("trusted base config is missing or not a regular file")
		}
		result = append(result, filepath.Join(root, filepath.FromSlash(name)))
	}
	return result, nil
}

func prepareOfflineManifest(root string) ([]LocalGateCheck, error) {
	filename := filepath.Join(root, ".ci-scope.json")
	original, err := readGatePolicyFile(filename, maxGateManifestBytes)
	if err != nil {
		return nil, errors.New("trusted base manifest is unavailable")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(original, &document); err != nil {
		return nil, errors.New("trusted base manifest is invalid")
	}
	var checks []json.RawMessage
	if err := json.Unmarshal(document["checks"], &checks); err != nil || len(checks) == 0 {
		return nil, errors.New("trusted base manifest has no checks")
	}
	active := make([]json.RawMessage, 0, len(checks))
	var skipped []LocalGateCheck
	for _, rawCheck := range checks {
		var check gateManifestCheck
		if err := json.Unmarshal(rawCheck, &check); err != nil || check.ID == "" || check.Type == "" {
			return nil, errors.New("trusted base manifest contains an invalid check")
		}
		if check.Type == "slop-review" {
			if check.Required != nil && *check.Required {
				return nil, errors.New("offline sandbox cannot execute a required local AI check")
			}
			skipped = append(skipped, LocalGateCheck{ID: check.ID, Status: "skipped", Required: false, Detail: "optional AI check skipped because the sandbox has no network access"})
			continue
		}
		switch check.Type {
		case "code-linter", "python-quality", "python-tests", "go-quality", "swift-quality", "swift-compile":
			active = append(active, rawCheck)
		default:
			return nil, fmt.Errorf("trusted manifest selects an unregistered offline adapter: %s", check.Type)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("trusted manifest has no runnable offline gates")
	}
	encodedChecks, err := json.Marshal(active)
	if err != nil {
		return nil, errors.New("could not prepare offline manifest")
	}
	document["checks"] = encodedChecks
	effective, err := json.Marshal(document)
	if err != nil {
		return nil, errors.New("could not prepare offline manifest")
	}
	if err := os.WriteFile(filepath.Join(root, ".ci-scope-offline.json"), effective, 0400); err != nil {
		return nil, errors.New("could not stage offline gate manifest")
	}
	return skipped, nil
}

func readGatePolicyFile(filename string, limit int64) ([]byte, error) {
	info, err := os.Lstat(filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > limit {
		return nil, errors.New("gate policy file is missing, non-regular, or too large")
	}
	return os.ReadFile(filename)
}

func safeRelativeGatePath(name string) bool {
	clean := path.Clean(name)
	return name != "" && clean == name && !path.IsAbs(name) && name != "." && !strings.HasPrefix(name, "../") && !strings.Contains(name, "\\")
}

func copyTrustedFile(baseRoot, headRoot, name string) error {
	if !safeRelativeGatePath(name) {
		return errors.New("unsafe trusted config path")
	}
	source := filepath.Join(baseRoot, filepath.FromSlash(name))
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("trusted base config is missing or not a regular file: %s", name)
	}
	destination := filepath.Join(headRoot, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("could not read trusted base config: %s", name)
	}
	if err := os.WriteFile(destination, content, 0400); err != nil {
		return fmt.Errorf("could not stage trusted base config: %s", name)
	}
	return nil
}

func extractGitHubArchive(src io.Reader, destination string, stripTop bool) error {
	compressed, err := gzip.NewReader(src)
	if err != nil {
		return errors.New("source archive is not valid gzip")
	}
	defer compressed.Close()
	return extractTar(compressed, destination, stripTop)
}
