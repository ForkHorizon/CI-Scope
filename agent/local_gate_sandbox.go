package agent

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

func localGateSandboxProfile(jobRoot, gatesRoot string, trustedPaths ...string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("local gate execution requires macOS sandbox support")
	}
	for _, value := range []string{jobRoot, gatesRoot} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value || value == "/" {
			return "", errors.New("sandbox paths must be absolute canonical paths")
		}
	}
	gitRoot := filepath.Join(jobRoot, ".git")
	profile := fmt.Sprintf(`(version 1)
(allow default)
(deny network*)
(deny file-read* (subpath "/Users"))
(deny file-read* (subpath "/private/tmp"))
(deny file-read* (subpath "/private/var/folders"))
(deny file-read* (subpath "/Library/Keychains"))
(deny file-read* (subpath "/System/Library/Keychains"))
(deny file-read* (subpath "/private/var/db/dslocal"))
(deny file-write*)
(deny mach-lookup (global-name "com.apple.securityd"))
(deny mach-lookup (global-name "com.apple.securityd.xpc"))
(deny mach-lookup (global-name "com.apple.SecurityServer"))
(allow file-read* (subpath %q))
(allow file-read* (subpath %q))
(allow file-write* (subpath %q))
	(deny file-write* (subpath %q))`, jobRoot, gatesRoot, jobRoot, gitRoot)
	for _, trustedPath := range trustedPaths {
		if !filepath.IsAbs(trustedPath) || filepath.Clean(trustedPath) != trustedPath || !strings.HasPrefix(trustedPath, jobRoot+string(filepath.Separator)) {
			return "", errors.New("trusted gate policy path is outside the job workspace")
		}
		profile += fmt.Sprintf("\n(deny file-write* (literal %q))", trustedPath)
	}
	return profile, nil
}

func sandboxEnvironment(jobRoot, gatesRoot, gitRoot, workspace string, gatesSHA string) []string {
	pathValue := strings.Join([]string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/go/bin", "/opt/homebrew/bin", "/Applications/Xcode.app/Contents/Developer/usr/bin", "/Applications/Xcode-beta.app/Contents/Developer/usr/bin"}, ":")
	return []string{
		"PATH=" + pathValue,
		"HOME=" + filepath.Join(jobRoot, "home"),
		"TMPDIR=" + filepath.Join(jobRoot, "tmp"),
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"CI_SCOPE_GATES_SHA=" + gatesSHA,
		"GIT_DIR=" + gitRoot,
		"GIT_WORK_TREE=" + workspace,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONNOUSERSITE=1",
		"GOPROXY=off",
		"GOSUMDB=off",
		"GOMODCACHE=" + filepath.Join(jobRoot, "gomodcache"),
		"GOPATH=" + filepath.Join(jobRoot, "gopath"),
		"GOCACHE=" + filepath.Join(jobRoot, "gocache"),
		"GOTOOLCHAIN=local",
		"CI_SCOPE_GATES_ROOT=" + gatesRoot,
	}
}
