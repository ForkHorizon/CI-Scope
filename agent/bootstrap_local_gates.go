package agent

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const localGateExecutorMode = "local-gates"

func loadBootstrapLocalGatesConfig(getenv func(string) string, config *BootstrapConfig) error {
	config.ExecutorMode = strings.TrimSpace(getenv("CI_SCOPE_EXECUTOR_MODE"))
	config.GatesRoot = strings.TrimSpace(getenv("CI_SCOPE_GATES_ROOT"))
	config.GatesSHA = strings.ToLower(strings.TrimSpace(getenv("CI_SCOPE_GATES_SHA")))
	config.GitHubCLIPath = strings.TrimSpace(getenv("CI_SCOPE_GITHUB_CLI"))
	config.GateWorkspaceRoot = strings.TrimSpace(getenv("CI_SCOPE_LOCAL_GATE_ROOT"))
	config.SandboxExecPath = strings.TrimSpace(getenv("CI_SCOPE_SANDBOX_EXEC"))
	if config.SandboxExecPath == "" {
		config.SandboxExecPath = "/usr/bin/sandbox-exec"
	}
	if config.ExecutorMode != localGateExecutorMode {
		return errors.New("CI_SCOPE_EXECUTOR_MODE must be local-gates; GitHub Actions/JIT execution is disabled")
	}
	if strings.TrimSpace(getenv("CI_SCOPE_RUNNER_EXECUTABLE")) != "" || strings.TrimSpace(getenv("CI_SCOPE_RUNNER_SCRIPT")) != "" || strings.TrimSpace(getenv("CI_SCOPE_RUNNER_WORKSPACE_ROOT")) != "" || strings.TrimSpace(getenv("CI_SCOPE_RUNNER_TEMP_ROOT")) != "" {
		return errors.New("Runner.Listener configuration is not allowed in local-gates mode")
	}
	for key, value := range map[string]string{
		"CI_SCOPE_GATES_ROOT":      config.GatesRoot,
		"CI_SCOPE_GITHUB_CLI":      config.GitHubCLIPath,
		"CI_SCOPE_LOCAL_GATE_ROOT": config.GateWorkspaceRoot,
		"CI_SCOPE_SANDBOX_EXEC":    config.SandboxExecPath,
	} {
		if !absoluteCleanPath(value) {
			return fmt.Errorf("%s must be an absolute clean path", key)
		}
	}
	if !fullCommitSHA.MatchString(config.GatesSHA) {
		return errors.New("CI_SCOPE_GATES_SHA must be a full immutable 40-character commit SHA")
	}
	if !strings.HasPrefix(config.GateWorkspaceRoot, "/private/tmp/") {
		return errors.New("CI_SCOPE_LOCAL_GATE_ROOT must be inside /private/tmp")
	}
	return nil
}

func absoluteCleanPath(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value && value != "/"
}
