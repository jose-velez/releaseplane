package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type StepStatus string

const (
	StepPending   StepStatus = "pending"
	StepRunning   StepStatus = "running"
	StepSucceeded StepStatus = "succeeded"
	StepFailed    StepStatus = "failed"
	StepSkipped   StepStatus = "skipped"
	StepCancelled StepStatus = "cancelled"
)

type Step struct {
	ID                 string
	Name               string
	Command            string
	Needs              []string
	WorkingDirectory   string
	Environment        map[string]string
	SensitiveValues    []string
	InheritEnvironment []string
	ToolPaths          []string
	Sandbox            SandboxPolicy
	Timeout            time.Duration
	Required           bool
}

type StepResult struct {
	StepID     string     `json:"stepId"`
	Status     StepStatus `json:"status"`
	ExitCode   int        `json:"exitCode"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt,omitempty"`
	FinishedAt time.Time  `json:"finishedAt,omitempty"`
}

type Executor interface {
	Run(context.Context, Step, io.Writer) StepResult
}

type ShellExecutor struct {
	Shell              string
	MaxOutputBytes     int
	InheritEnvironment []string
}

func (e ShellExecutor) Run(ctx context.Context, step Step, output io.Writer) StepResult {
	result := StepResult{StepID: step.ID, Status: StepRunning, ExitCode: -1, StartedAt: time.Now().UTC()}
	if step.Command == "" {
		return finishStep(result, StepFailed, errors.New("step command is empty"), -1, "")
	}

	timeout := step.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell := e.Shell
	if shell == "" {
		shell = "/bin/zsh"
	}
	inherit := step.InheritEnvironment
	if inherit == nil {
		inherit = e.InheritEnvironment
	}
	// Capture authority-bearing paths before applying the step environment.
	// Manifest values are command input; they must never influence the sandbox
	// profile, even when a caller bypasses config validation.
	trustedEnvironment := inheritedEnvironment(inherit, nil)
	trustedEnvironment = prependTrustedToolPaths(trustedEnvironment, step.ToolPaths)
	trustedEnvironment = addTrustedDeveloperDirectory(trustedEnvironment)
	trustedEnvironment = addTrustedGoToolchain(trustedEnvironment)
	temporaryRoot := ""
	temporaryHome := ""
	if step.Sandbox.Enabled {
		var rootErr error
		temporaryRoot, rootErr = os.MkdirTemp("", "releaseplane-sandbox-")
		if rootErr != nil {
			return finishStep(result, StepFailed, fmt.Errorf("create sandbox root: %w", rootErr), -1, "")
		}
		defer os.RemoveAll(temporaryRoot)
		for _, directory := range []string{"home", "tmp", "cache", "config", "data", "state", "run"} {
			if err := os.Mkdir(filepath.Join(temporaryRoot, directory), 0o700); err != nil {
				return finishStep(result, StepFailed, fmt.Errorf("create sandbox %s: %w", directory, err), -1, "")
			}
		}
		temporaryHome = filepath.Join(temporaryRoot, "home")
	} else if !contains(inherit, "HOME") {
		var homeErr error
		temporaryHome, homeErr = os.MkdirTemp("", "releaseplane-home-")
		if homeErr != nil {
			return finishStep(result, StepFailed, fmt.Errorf("create isolated home: %w", homeErr), -1, "")
		}
		defer os.RemoveAll(temporaryHome)
	}
	environment := inheritedEnvironment(inherit, step.Environment)
	environment = prependTrustedToolPaths(environment, step.ToolPaths)
	sandbox := step.Sandbox
	if step.Sandbox.Enabled {
		environment = isolateSandboxEnvironment(environment, trustedEnvironment, temporaryRoot)
		sandbox.ReadOnlyPaths = append([]string{}, sandbox.ReadOnlyPaths...)
		sandbox.WritablePaths = append(append([]string{}, sandbox.WritablePaths...), temporaryRoot)
	} else if temporaryHome != "" {
		environment = append(environment, "HOME="+temporaryHome)
	}
	workingDirectory := step.WorkingDirectory
	if workingDirectory == "" {
		var directoryErr error
		workingDirectory, directoryErr = os.Getwd()
		if directoryErr != nil {
			return finishStep(result, StepFailed, fmt.Errorf("resolve working directory: %w", directoryErr), -1, "")
		}
	}
	workingDirectory, err := filepath.Abs(workingDirectory)
	if err != nil {
		return finishStep(result, StepFailed, fmt.Errorf("resolve working directory: %w", err), -1, "")
	}
	executable, arguments, err := shellInvocation(shellInvocationRequest{
		GOOS:               runtime.GOOS,
		Shell:              shell,
		Command:            step.Command,
		WorkingDirectory:   workingDirectory,
		Environment:        environment,
		TrustedEnvironment: trustedEnvironment,
		Sandbox:            sandbox,
	}, exec.LookPath)
	if err != nil {
		return finishStep(result, StepFailed, err, -1, "")
	}
	cmd := exec.Command(executable, arguments...)
	cmd.Dir = workingDirectory
	cmd.Env = environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	limit := e.MaxOutputBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	buffer := &limitedBuffer{limit: limit}
	writer := &lockedWriter{writer: buffer}
	cmd.Stdout = writer
	cmd.Stderr = writer

	if err := cmd.Start(); err != nil {
		return finishStep(result, StepFailed, fmt.Errorf("start command: %w", err), -1, buffer.String())
	}

	done := make(chan struct{})
	go func(pid int) {
		select {
		case <-runCtx.Done():
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		case <-done:
		}
	}(cmd.Process.Pid)

	err = cmd.Wait()
	close(done)
	exitCode := cmd.ProcessState.ExitCode()
	captured := redactOutput(buffer.String(), step.SensitiveValues)
	if output != nil && captured != "" {
		_, _ = output.Write([]byte(captured))
	}
	if runCtx.Err() != nil {
		status := StepCancelled
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			status = StepFailed
		}
		return finishStep(result, status, runCtx.Err(), exitCode, captured)
	}
	if err != nil {
		return finishStep(result, StepFailed, err, exitCode, captured)
	}
	return finishStep(result, StepSucceeded, nil, exitCode, captured)
}

func redactOutput(value string, secrets []string) string {
	unique := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		if secret != "" {
			unique[secret] = struct{}{}
		}
	}
	if len(unique) == 0 {
		return value
	}
	ordered := make([]string, 0, len(unique))
	for secret := range unique {
		ordered = append(ordered, secret)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) == len(ordered[j]) {
			return ordered[i] < ordered[j]
		}
		return len(ordered[i]) > len(ordered[j])
	})
	var redacted strings.Builder
	redacted.Grow(len(value))
	for offset := 0; offset < len(value); {
		matched := ""
		for _, secret := range ordered {
			if strings.HasPrefix(value[offset:], secret) {
				matched = secret
				break
			}
		}
		if matched != "" {
			redacted.WriteString("[REDACTED]")
			offset += len(matched)
			continue
		}
		redacted.WriteByte(value[offset])
		offset++
	}
	return redacted.String()
}

func inheritedEnvironment(names []string, overrides map[string]string) []string {
	if names == nil {
		names = []string{
			"PATH", "TMPDIR", "LANG", "LC_ALL", "SHELL", "USER", "LOGNAME",
			"GOROOT", "GOTOOLDIR", "JAVA_HOME", "SDKROOT", "DEVELOPER_DIR", "NODE_PATH", "RUSTUP_HOME",
			"GOCACHE", "GOPATH", "CLANG_MODULE_CACHE_PATH", "SWIFTPM_MODULECACHE_OVERRIDE",
		}
	}
	values := make(map[string]string, len(names))
	for _, name := range names {
		if value, exists := os.LookupEnv(name); exists {
			values[name] = value
		}
	}
	for name, value := range overrides {
		values[name] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	environment := make([]string, 0, len(keys))
	for _, key := range keys {
		environment = append(environment, key+"="+values[key])
	}
	return environment
}

func addTrustedDeveloperDirectory(environment []string) []string {
	if runtime.GOOS != "darwin" {
		return environment
	}
	values := environmentMap(environment)
	directory := strings.TrimSpace(values["DEVELOPER_DIR"])
	if directory == "" {
		command := exec.Command("/usr/bin/xcode-select", "-p")
		output, err := command.Output()
		if err != nil {
			return environment
		}
		directory = strings.TrimSpace(string(output))
	}
	if !filepath.IsAbs(directory) {
		return environment
	}
	environment = setEnvironment(environment, "DEVELOPER_DIR", directory)
	xcrunEnvironment := []string{"DEVELOPER_DIR=" + directory, "PATH=/usr/bin:/bin"}
	platform := filepath.Join(directory, "Platforms", "MacOSX.platform")
	if info, err := os.Stat(platform); err == nil && info.IsDir() {
		environment = setEnvironment(environment, "SWIFTPM_PLATFORM_PATH_macosx", platform)
	}
	if values["SDKROOT"] == "" {
		// Resolve the versioned SDK before entering Seatbelt. Inside the sandbox,
		// xcrun cannot atomically refresh its per-user cache without gaining write
		// access outside the step's private temp directory. SwiftPM also needs the
		// versioned path (rather than the generic MacOSX.sdk symlink) to add the
		// platform Developer frameworks that contain Swift Testing.
		command := exec.Command("/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-path")
		command.Env = xcrunEnvironment
		if output, err := command.Output(); err == nil {
			sdk := strings.TrimSpace(string(output))
			canonicalDeveloper := canonicalSandboxPath(directory)
			canonicalSDK := canonicalSandboxPath(sdk)
			if relative, relErr := filepath.Rel(canonicalDeveloper, canonicalSDK); relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
				if info, statErr := os.Stat(canonicalSDK); statErr == nil && info.IsDir() {
					// Preserve xcrun's versioned symlink in the environment. SwiftPM
					// uses its basename to recognize an Apple platform SDK; the sandbox
					// profile separately canonicalizes the read grant.
					environment = setEnvironment(environment, "SDKROOT", sdk)
					environment = setEnvironment(environment, "SWIFTPM_SDKROOT_macosx", sdk)
				}
			}
		}
	}
	// SwiftPM invokes xcrun directly when it derives XCTest's executable path.
	// Warm that lookup before Seatbelt starts, then grant the step read-only
	// access to the single cache file. This avoids granting write access to the
	// user's Darwin temp directory while preserving ordinary `swift test`.
	xctest := exec.Command("/usr/bin/xcrun", "--sdk", "macosx", "--find", "xctest")
	xctest.Env = xcrunEnvironment
	_ = xctest.Run()
	if cachePath := filepath.Join(os.TempDir(), "xcrun_db"); filepath.IsAbs(cachePath) {
		if info, err := os.Stat(cachePath); err == nil && info.Mode().IsRegular() {
			environment = setEnvironment(environment, "RELEASEPLANE_XCRUN_CACHE_PATH", cachePath)
		}
	}
	toolchainBin := filepath.Join(directory, "Toolchains", "XcodeDefault.xctoolchain", "usr", "bin")
	developerBin := filepath.Join(directory, "usr", "bin")
	environment = setEnvironment(environment, "PATH", prependExistingPathDirectories(environmentMap(environment)["PATH"], toolchainBin, developerBin))
	return environment
}

func addTrustedGoToolchain(environment []string) []string {
	values := environmentMap(environment)
	if values["GOROOT"] != "" && values["GOTOOLDIR"] != "" {
		return environment
	}
	goExecutable, err := exec.LookPath("go")
	if err != nil || !filepath.IsAbs(goExecutable) {
		return environment
	}
	command := exec.Command(goExecutable, "env", "-json", "GOROOT", "GOTOOLDIR")
	output, err := command.Output()
	if err != nil {
		return environment
	}
	var discovered map[string]string
	if json.Unmarshal(output, &discovered) != nil {
		return environment
	}
	for _, name := range []string{"GOROOT", "GOTOOLDIR"} {
		if values[name] != "" {
			continue
		}
		path := strings.TrimSpace(discovered[name])
		if !filepath.IsAbs(path) {
			continue
		}
		environment = setEnvironment(environment, name, path)
	}
	return environment
}

func prependExistingPathDirectories(path string, candidates ...string) string {
	ordered := make([]string, 0, len(candidates)+len(filepath.SplitList(path)))
	seen := make(map[string]struct{})
	for _, candidate := range append(candidates, filepath.SplitList(path)...) {
		candidate = filepath.Clean(candidate)
		if candidate == "." || !filepath.IsAbs(candidate) {
			continue
		}
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		ordered = append(ordered, candidate)
	}
	return strings.Join(ordered, string(filepath.ListSeparator))
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func setEnvironment(environment []string, name, value string) []string {
	prefix := name + "="
	for index, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			environment[index] = prefix + value
			return environment
		}
	}
	return append(environment, prefix+value)
}

func prependTrustedToolPaths(environment []string, toolPaths []string) []string {
	if len(toolPaths) == 0 {
		return environment
	}
	values := environmentMap(environment)
	paths := make([]string, 0, len(toolPaths)+8)
	seen := make(map[string]struct{}, len(toolPaths)+8)
	appendPath := func(path string) {
		if path == "" || strings.ContainsAny(path, "\x00\r\n") || !filepath.IsAbs(path) {
			return
		}
		path = filepath.Clean(path)
		if _, exists := seen[path]; exists {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for _, path := range toolPaths {
		appendPath(path)
	}
	for _, path := range filepath.SplitList(values["PATH"]) {
		appendPath(path)
	}
	return setEnvironment(environment, "PATH", strings.Join(paths, string(filepath.ListSeparator)))
}

func unsetEnvironment(environment []string, name string) []string {
	prefix := name + "="
	result := environment[:0]
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	return result
}

func unsetEnvironmentPrefix(environment []string, prefix string) []string {
	result := environment[:0]
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	return result
}

// isolateSandboxEnvironment pins every path that tools commonly interpret as
// a home, cache, configuration, runtime, or toolchain location. Writable paths
// are private to this step. Read-only toolchain locations come only from the
// daemon's inherited environment and are separately used to build the profile.
func isolateSandboxEnvironment(environment, trusted []string, root string) []string {
	private := map[string]string{
		"HOME":                         filepath.Join(root, "home"),
		"CFFIXED_USER_HOME":            filepath.Join(root, "home"),
		"TMPDIR":                       filepath.Join(root, "tmp"),
		"TMP":                          filepath.Join(root, "tmp"),
		"TEMP":                         filepath.Join(root, "tmp"),
		"XDG_CACHE_HOME":               filepath.Join(root, "cache", "xdg"),
		"XDG_CONFIG_HOME":              filepath.Join(root, "config"),
		"XDG_DATA_HOME":                filepath.Join(root, "data"),
		"XDG_STATE_HOME":               filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR":              filepath.Join(root, "run"),
		"GOCACHE":                      filepath.Join(root, "cache", "go-build"),
		"GOMODCACHE":                   filepath.Join(root, "cache", "go-mod"),
		"GOPATH":                       filepath.Join(root, "cache", "go-path"),
		"GOENV":                        filepath.Join(root, "config", "go", "env"),
		"CLANG_MODULE_CACHE_PATH":      filepath.Join(root, "cache", "clang"),
		"SWIFTPM_MODULECACHE_OVERRIDE": filepath.Join(root, "cache", "swiftpm"),
		"NPM_CONFIG_CACHE":             filepath.Join(root, "cache", "npm"),
		"NPM_CONFIG_USERCONFIG":        filepath.Join(root, "config", "npmrc"),
		"YARN_CACHE_FOLDER":            filepath.Join(root, "cache", "yarn"),
		"PNPM_HOME":                    filepath.Join(root, "home", "pnpm"),
		"CARGO_HOME":                   filepath.Join(root, "home", "cargo"),
		"GRADLE_USER_HOME":             filepath.Join(root, "home", "gradle"),
		"PIP_CACHE_DIR":                filepath.Join(root, "cache", "pip"),
		"PIP_CONFIG_FILE":              filepath.Join(root, "config", "pip.conf"),
		"BUNDLE_PATH":                  filepath.Join(root, "cache", "bundle"),
		"GEM_HOME":                     filepath.Join(root, "home", "gems"),
	}
	for name, value := range private {
		environment = setEnvironment(environment, name, value)
	}

	trustedValues := environmentMap(trusted)
	environment = unsetEnvironmentPrefix(environment, "SWIFTPM_PLATFORM_PATH_")
	environment = unsetEnvironmentPrefix(environment, "SWIFTPM_SDKROOT_")
	for _, name := range []string{"PATH", "GOROOT", "GOTOOLDIR", "JAVA_HOME", "SDKROOT", "DEVELOPER_DIR", "SWIFTPM_PLATFORM_PATH_macosx", "SWIFTPM_SDKROOT_macosx", "NODE_PATH", "RUSTUP_HOME"} {
		environment = unsetEnvironment(environment, name)
		if value := trustedValues[name]; value != "" {
			environment = setEnvironment(environment, name, value)
		}
	}
	if trustedValues["PATH"] == "" {
		environment = setEnvironment(environment, "PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	}
	return environment
}

func finishStep(result StepResult, status StepStatus, err error, exitCode int, output string) StepResult {
	result.Status = status
	result.ExitCode = exitCode
	result.Output = output
	result.FinishedAt = time.Now().UTC()
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

type lockedWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

type limitedBuffer struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(p)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buffer.Write(p[:remaining])
			b.truncated = true
		} else {
			_, _ = b.buffer.Write(p)
		}
	} else {
		b.truncated = true
	}
	return written, nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	value := b.buffer.String()
	if b.truncated {
		value += "\n[output truncated after " + strconv.Itoa(b.limit) + " bytes]\n"
	}
	return value
}
