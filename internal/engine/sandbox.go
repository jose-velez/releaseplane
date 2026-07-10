package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// SandboxPolicy constrains a host step. Enabled policies fail closed unless the
// platform can provide the requested sandbox. Read-only and writable paths are
// explicit extensions to the worktree and isolated HOME/temp/cache
// directories. Toolchain paths are supplied separately from trusted daemon
// state; the step environment is never an authority source.
type SandboxPolicy struct {
	Enabled       bool
	AllowNetwork  bool
	ReadOnlyPaths []string
	WritablePaths []string
}

type shellInvocationRequest struct {
	GOOS               string
	Shell              string
	Command            string
	WorkingDirectory   string
	Environment        []string
	TrustedEnvironment []string
	Sandbox            SandboxPolicy
}

type executableLookup func(string) (string, error)

const macOSSandboxExecutable = "/usr/bin/sandbox-exec"

func shellInvocation(request shellInvocationRequest, lookup executableLookup) (string, []string, error) {
	if !request.Sandbox.Enabled {
		return request.Shell, []string{"-lc", request.Command}, nil
	}
	if request.GOOS != "darwin" {
		return "", nil, fmt.Errorf("host sandbox is enabled but unsupported on %s", request.GOOS)
	}
	if lookup == nil {
		return "", nil, errors.New("host sandbox is enabled but sandbox-exec lookup is unavailable")
	}
	sandboxExecutable, err := lookup(macOSSandboxExecutable)
	if err != nil {
		return "", nil, fmt.Errorf("host sandbox is enabled but sandbox-exec is unavailable: %w", err)
	}
	if !filepath.IsAbs(sandboxExecutable) {
		return "", nil, fmt.Errorf("host sandbox is enabled but sandbox-exec resolved to non-absolute path %q", sandboxExecutable)
	}
	profile, err := macOSSandboxProfile(request)
	if err != nil {
		return "", nil, fmt.Errorf("build host sandbox profile: %w", err)
	}
	return sandboxExecutable, []string{"-p", profile, request.Shell, "-lc", request.Command}, nil
}

func macOSSandboxProfile(request shellInvocationRequest) (string, error) {
	readable := make(map[string]struct{})
	writable := make(map[string]struct{})
	metadataOnly := make(map[string]struct{})

	workingDirectory, err := requiredSandboxPath("working directory", request.WorkingDirectory)
	if err != nil {
		return "", err
	}
	addSandboxPath(writable, workingDirectory)
	addSandboxPath(readable, workingDirectory)

	shell, err := requiredSandboxPath("shell", request.Shell)
	if err != nil {
		return "", err
	}
	addSandboxPath(readable, shell)
	for _, path := range sandboxSystemReadPaths {
		if normalized := optionalSandboxPath(path); normalized != "" {
			addSandboxPath(readable, normalized)
		}
	}

	for _, path := range request.Sandbox.ReadOnlyPaths {
		normalized, pathErr := requiredSandboxPath("read-only path", path)
		if pathErr != nil {
			return "", pathErr
		}
		addSandboxPath(readable, normalized)
	}
	for _, path := range request.Sandbox.WritablePaths {
		normalized, pathErr := requiredSandboxPath("writable path", path)
		if pathErr != nil {
			return "", pathErr
		}
		addSandboxPath(writable, normalized)
		addSandboxPath(readable, normalized)
	}

	trustedEnvironment := environmentMap(request.TrustedEnvironment)
	for _, name := range sandboxReadableEnvironmentPaths {
		for _, path := range splitEnvironmentPaths(name, trustedEnvironment[name]) {
			addSandboxPath(readable, path)
			if name == "DEVELOPER_DIR" && filepath.Base(path) == "Developer" {
				addSandboxPath(readable, filepath.Dir(path))
			}
		}
	}
	for _, path := range filepath.SplitList(trustedEnvironment["PATH"]) {
		path = optionalSandboxPath(path)
		if path == "" {
			continue
		}
		addSandboxPath(readable, path)
		// Tool managers commonly expose symlinks in a bin directory whose targets
		// live beside that directory (for example Homebrew's Cellar).
		if parent := filepath.Dir(path); parent != path && parent != string(filepath.Separator) {
			addSandboxPath(readable, parent)
		}
	}
	for path := range readable {
		addSandboxAncestors(metadataOnly, path)
	}
	for path := range writable {
		addSandboxAncestors(metadataOnly, path)
	}

	var profile strings.Builder
	profile.WriteString("(version 1)\n")
	profile.WriteString("(deny default)\n")
	profile.WriteString("(import \"system.sb\")\n")
	profile.WriteString("(allow process-fork)\n")
	profile.WriteString("(allow process-exec)\n")
	profile.WriteString("(allow signal (target same-sandbox))\n")
	if request.Sandbox.AllowNetwork {
		profile.WriteString("(allow network*)\n")
	} else {
		profile.WriteString("(deny network*)\n")
	}
	writeSandboxPathRule(&profile, "file-read*", readable)
	writeSandboxLiteralRule(&profile, "file-read-metadata", metadataOnly)
	writeSandboxPathRule(&profile, "file-write*", writable)
	return profile.String(), nil
}

var sandboxReadableEnvironmentPaths = []string{
	"RELEASEPLANE_XCRUN_CACHE_PATH",
	"GOROOT",
	"GOTOOLDIR",
	"GOMODCACHE",
	"JAVA_HOME",
	"SDKROOT",
	"DEVELOPER_DIR",
	"SWIFTPM_PLATFORM_PATH_macosx",
	"SWIFTPM_SDKROOT_macosx",
	"NODE_PATH",
	"RUSTUP_HOME",
}

var sandboxSystemReadPaths = []string{
	"/Library/Preferences/com.apple.dt.Xcode.plist",
	"/private/etc/hosts",
	"/private/etc/resolv.conf",
	"/private/etc/ssl",
}

func environmentMap(environment []string) map[string]string {
	result := make(map[string]string, len(environment))
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if ok && name != "" {
			result[name] = value
		}
	}
	return result
}

func splitEnvironmentPaths(name, value string) []string {
	if value == "" {
		return nil
	}
	values := []string{value}
	if name == "PATH" || name == "GOPATH" || name == "NODE_PATH" {
		values = filepath.SplitList(value)
	}
	result := make([]string, 0, len(values))
	for _, candidate := range values {
		if path := optionalSandboxPath(candidate); path != "" {
			result = append(result, path)
		}
	}
	return result
}

func requiredSandboxPath(kind, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%s is required", kind)
	}
	if strings.ContainsAny(path, "\x00\r\n") {
		return "", fmt.Errorf("%s contains an unsupported control character", kind)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be absolute: %q", kind, path)
	}
	return canonicalSandboxPath(path), nil
}

func optionalSandboxPath(path string) string {
	if path == "" || strings.ContainsAny(path, "\x00\r\n") || !filepath.IsAbs(path) {
		return ""
	}
	return canonicalSandboxPath(path)
}

// canonicalSandboxPath resolves existing symlinked prefixes such as macOS's
// /var -> /private/var. Seatbelt evaluates the canonical vnode path, so an
// unresolved alias would look allowed in the profile but still fail at run
// time. Non-existent suffixes are reattached to the nearest existing parent.
func canonicalSandboxPath(path string) string {
	clean := filepath.Clean(path)
	current := clean
	suffix := make([]string, 0)
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return clean
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func addSandboxPath(paths map[string]struct{}, path string) {
	if path != "" {
		paths[path] = struct{}{}
	}
}

func addSandboxAncestors(paths map[string]struct{}, path string) {
	current := filepath.Dir(path)
	for {
		if current == "" || current == "." {
			return
		}
		paths[current] = struct{}{}
		parent := filepath.Dir(current)
		if parent == current {
			return
		}
		current = parent
	}
}

func writeSandboxPathRule(profile *strings.Builder, operation string, paths map[string]struct{}) {
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	profile.WriteString("(allow ")
	profile.WriteString(operation)
	for _, path := range ordered {
		profile.WriteString("\n  (literal ")
		profile.WriteString(sandboxString(path))
		profile.WriteString(")\n  (subpath ")
		profile.WriteString(sandboxString(path))
		profile.WriteString(")")
	}
	profile.WriteString(")\n")
}

func writeSandboxLiteralRule(profile *strings.Builder, operation string, paths map[string]struct{}) {
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	profile.WriteString("(allow ")
	profile.WriteString(operation)
	for _, path := range ordered {
		profile.WriteString("\n  (literal ")
		profile.WriteString(sandboxString(path))
		profile.WriteString(")")
	}
	profile.WriteString(")\n")
}

func sandboxString(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	return "\"" + value + "\""
}
