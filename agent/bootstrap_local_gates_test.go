package agent

import (
	"strings"
	"testing"
)

func TestLocalGateBootstrapRequiresExplicitPinnedMode(t *testing.T) {
	values := map[string]string{
		"CI_SCOPE_EXECUTOR_MODE":   localGateExecutorMode,
		"CI_SCOPE_GATES_ROOT":      "/opt/ci-gates",
		"CI_SCOPE_GATES_SHA":       strings.Repeat("a", 40),
		"CI_SCOPE_GITHUB_CLI":      "/opt/homebrew/bin/gh",
		"CI_SCOPE_LOCAL_GATE_ROOT": "/private/tmp/ci-scope-jobs",
		"CI_SCOPE_SANDBOX_EXEC":    "/usr/bin/sandbox-exec",
	}
	getenv := func(key string) string { return values[key] }
	var config BootstrapConfig
	if err := loadBootstrapLocalGatesConfig(getenv, &config); err != nil {
		t.Fatalf("valid local-gates config rejected: %v", err)
	}
	if config.ExecutorMode != localGateExecutorMode || config.GatesSHA != strings.Repeat("a", 40) {
		t.Fatalf("config = %+v", config)
	}

	values["CI_SCOPE_EXECUTOR_MODE"] = ""
	if err := loadBootstrapLocalGatesConfig(getenv, &config); err == nil || !strings.Contains(err.Error(), "JIT execution is disabled") {
		t.Fatalf("missing executor mode error = %v", err)
	}
	values["CI_SCOPE_EXECUTOR_MODE"] = localGateExecutorMode
	values["CI_SCOPE_RUNNER_EXECUTABLE"] = "/opt/runner/Runner.Listener"
	if err := loadBootstrapLocalGatesConfig(getenv, &config); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("Runner.Listener fallback error = %v", err)
	}
}

func TestLocalGateBootstrapRejectsFloatingOrUnsafePaths(t *testing.T) {
	values := map[string]string{
		"CI_SCOPE_EXECUTOR_MODE":   localGateExecutorMode,
		"CI_SCOPE_GATES_ROOT":      "/opt/ci-gates",
		"CI_SCOPE_GATES_SHA":       "main",
		"CI_SCOPE_GITHUB_CLI":      "/opt/homebrew/bin/gh",
		"CI_SCOPE_LOCAL_GATE_ROOT": "/tmp/ci-scope-jobs",
	}
	getenv := func(key string) string { return values[key] }
	if err := loadBootstrapLocalGatesConfig(getenv, &BootstrapConfig{}); err == nil {
		t.Fatal("floating gates ref or unsafe temp root accepted")
	}
	values["CI_SCOPE_GATES_SHA"] = strings.Repeat("b", 40)
	values["CI_SCOPE_LOCAL_GATE_ROOT"] = "/private/tmp/../Users/daliys"
	if err := loadBootstrapLocalGatesConfig(getenv, &BootstrapConfig{}); err == nil {
		t.Fatal("path traversal workspace root accepted")
	}
}
