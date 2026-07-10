package engine

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestShellExecutorSandboxIntegration(t *testing.T) {
	if os.Getenv("RELEASEPLANE_RUN_SANDBOX_INTEGRATION") != "1" {
		t.Skip("set RELEASEPLANE_RUN_SANDBOX_INTEGRATION=1 to exercise macOS sandbox-exec")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox integration")
	}
	workspace := t.TempDir()
	outside := t.TempDir()
	secretPath := filepath.Join(outside, "must-not-read")
	if err := os.WriteFile(secretPath, []byte("sensitive"), 0o600); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(workspace, "allowed-output")
	gitControlPath := filepath.Join(workspace, ".git")
	if err := os.WriteFile(gitControlPath, []byte("gitdir: safe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := fmt.Sprintf("if /bin/cat %s >/dev/null 2>&1; then exit 91; fi; if printf hostile > %s 2>/dev/null; then exit 93; fi; printf sandboxed > %s",
		strconv.Quote(secretPath), strconv.Quote(gitControlPath), strconv.Quote(outputPath))
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "sandbox-integration", Command: command, WorkingDirectory: workspace,
		Environment: map[string]string{"PATH": outside, "HOME": outside, "GOCACHE": outside},
		Sandbox:     SandboxPolicy{Enabled: true}, Timeout: 10 * time.Second,
	}, nil)
	if result.Status != StepSucceeded {
		t.Fatalf("sandboxed step = %+v", result)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil || string(data) != "sandboxed" {
		t.Fatalf("allowed write = %q, %v", data, err)
	}
	gitControl, err := os.ReadFile(gitControlPath)
	if err != nil || string(gitControl) != "gitdir: safe\n" {
		t.Fatalf("Git control file was mutable: %q, %v", gitControl, err)
	}
}

func TestShellExecutorSandboxAllowsPinnedToolPath(t *testing.T) {
	if os.Getenv("RELEASEPLANE_RUN_SANDBOX_INTEGRATION") != "1" {
		t.Skip("set RELEASEPLANE_RUN_SANDBOX_INTEGRATION=1 to exercise macOS sandbox-exec")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox integration")
	}
	toolDirectory := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(toolDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(toolDirectory, "releaseplane-fixture-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf pinned-tool\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "pinned-tool", Command: "releaseplane-fixture-tool",
		WorkingDirectory: t.TempDir(), ToolPaths: []string{toolDirectory},
		Sandbox: SandboxPolicy{Enabled: true}, Timeout: 10 * time.Second,
	}, nil)
	if result.Status != StepSucceeded || !strings.Contains(result.Output, "pinned-tool") {
		t.Fatalf("pinned tool step = %+v", result)
	}
}

func TestIsolateSandboxEnvironmentPinsAuthorityPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	got := environmentMap(isolateSandboxEnvironment(
		[]string{"PATH=/attacker/bin", "HOME=/attacker", "GOCACHE=/attacker/cache", "GOROOT=/attacker/go", "GOMODCACHE=/attacker/mod", "SWIFTPM_PLATFORM_PATH_macosx=/attacker/Xcode"},
		[]string{"PATH=/trusted/bin:/usr/bin", "GOROOT=/trusted/go", "GOMODCACHE=/trusted/go-mod", "SWIFTPM_PLATFORM_PATH_macosx=/trusted/Xcode", "RELEASEPLANE_XCRUN_CACHE_PATH=/private/tmp/xcrun_db"},
		root,
	))
	if got["PATH"] != "/trusted/bin:/usr/bin" || got["GOROOT"] != "/trusted/go" {
		t.Fatalf("trusted tool paths not pinned: %#v", got)
	}
	for name, value := range map[string]string{
		"HOME": root + "/home", "CFFIXED_USER_HOME": root + "/home", "TMPDIR": root + "/tmp", "GOCACHE": root + "/cache/go-build",
		"GOMODCACHE": root + "/cache/go-mod", "NPM_CONFIG_CACHE": root + "/cache/npm", "SWIFTPM_PLATFORM_PATH_macosx": "/trusted/Xcode",
	} {
		if got[name] != value {
			t.Errorf("%s = %q, want %q", name, got[name], value)
		}
	}
	for _, value := range got {
		if strings.Contains(value, "/attacker") {
			t.Fatalf("attacker-controlled authority survived isolation: %#v", got)
		}
	}
	if _, exposed := got["RELEASEPLANE_XCRUN_CACHE_PATH"]; exposed {
		t.Fatalf("internal sandbox authority leaked into the step environment: %#v", got)
	}
}

func TestPrependTrustedToolPaths(t *testing.T) {
	environment := prependTrustedToolPaths(
		[]string{"HOME=/tmp/home", "PATH=/usr/bin:/bin"},
		[]string{"/opt/project/node/bin", "/usr/bin", "relative/bin", "/opt/project/node/bin"},
	)
	values := environmentMap(environment)
	if got, want := values["PATH"], "/opt/project/node/bin:/usr/bin:/bin"; got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
	if values["HOME"] != "/tmp/home" {
		t.Fatalf("HOME changed: %#v", values)
	}
}

func TestShellExecutorSandboxNetworkIntegration(t *testing.T) {
	if os.Getenv("RELEASEPLANE_RUN_SANDBOX_INTEGRATION") != "1" {
		t.Skip("set RELEASEPLANE_RUN_SANDBOX_INTEGRATION=1 to exercise macOS sandbox-exec")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox integration")
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte("reachable"))
	}))
	defer server.Close()
	workspace := t.TempDir()

	denied := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "network-denied", WorkingDirectory: workspace,
		Command: fmt.Sprintf("if /usr/bin/curl -fsS %s >/dev/null 2>&1; then exit 92; fi; printf denied", strconv.Quote(server.URL)),
		Sandbox: SandboxPolicy{Enabled: true}, Timeout: 10 * time.Second,
	}, nil)
	if denied.Status != StepSucceeded || denied.Output != "denied" {
		t.Fatalf("offline sandbox reached network: %+v", denied)
	}

	allowed := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "network-allowed", WorkingDirectory: workspace,
		Command: fmt.Sprintf("/usr/bin/curl -fsS %s", strconv.Quote(server.URL)),
		Sandbox: SandboxPolicy{Enabled: true, AllowNetwork: true}, Timeout: 10 * time.Second,
	}, nil)
	if allowed.Status != StepSucceeded || allowed.Output != "reachable" {
		t.Fatalf("network-enabled sandbox could not reach endpoint: %+v", allowed)
	}
}

func TestShellExecutorToolchainIntegration(t *testing.T) {
	repository := os.Getenv("RELEASEPLANE_TOOLCHAIN_REPOSITORY")
	if repository == "" {
		t.Skip("set RELEASEPLANE_TOOLCHAIN_REPOSITORY to exercise real Go and Swift toolchains inside Seatbelt")
	}
	for _, test := range []struct {
		name         string
		command      string
		allowNetwork bool
	}{
		{name: "go", command: "go test ./internal/config", allowNetwork: true},
		{name: "xcrun", command: "/usr/bin/xcrun --sdk macosx --find xctest"},
		{name: "swift", command: "swift test --disable-sandbox --package-path apps/macos"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := (ShellExecutor{}).Run(context.Background(), Step{
				ID: test.name, Command: test.command, WorkingDirectory: repository,
				Sandbox: SandboxPolicy{Enabled: true, AllowNetwork: test.allowNetwork}, Timeout: 2 * time.Minute,
			}, nil)
			if result.Status != StepSucceeded {
				t.Fatalf("sandboxed %s toolchain = %+v", test.name, result)
			}
		})
	}
}

func TestShellExecutorSuccessAndEnvironment(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID:          "hello",
		Command:     `printf "hello-$RELEASEPLANE_TEST"`,
		Environment: map[string]string{"RELEASEPLANE_TEST": "world"},
		Timeout:     time.Second,
	}, nil)
	if result.Status != StepSucceeded || result.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Output != "hello-world" {
		t.Fatalf("unexpected output %q", result.Output)
	}
}

func TestShellExecutorFailure(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{ID: "fail", Command: "exit 7", Timeout: time.Second}, nil)
	if result.Status != StepFailed || result.ExitCode != 7 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestShellExecutorTimeout(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{ID: "timeout", Command: "sleep 5", Timeout: 25 * time.Millisecond}, nil)
	if result.Status != StepFailed || !strings.Contains(result.Error, "deadline exceeded") {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestShellExecutorTruncatesCapturedOutput(t *testing.T) {
	result := (ShellExecutor{MaxOutputBytes: 5}).Run(context.Background(), Step{ID: "large", Command: "printf 123456789", Timeout: time.Second}, nil)
	if !strings.Contains(result.Output, "output truncated") {
		t.Fatalf("expected truncation marker, got %q", result.Output)
	}
}

func TestShellExecutorDoesNotInheritArbitrarySecrets(t *testing.T) {
	t.Setenv("RELEASEPLANE_SECRET_THAT_MUST_NOT_LEAK", "sensitive")
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "environment", Command: `test -z "$RELEASEPLANE_SECRET_THAT_MUST_NOT_LEAK" && printf safe`, Timeout: time.Second,
	}, nil)
	if result.Status != StepSucceeded || result.Output != "safe" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestShellExecutorRedactsSecretsFromEvidenceAndLogs(t *testing.T) {
	var log bytes.Buffer
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "redact", Command: `printf '%s' "$DEPLOY_TOKEN"`, Environment: map[string]string{"DEPLOY_TOKEN": "super-secret-token"},
		SensitiveValues: []string{"super-secret-token"}, Timeout: time.Second,
	}, &log)
	if result.Status != StepSucceeded || result.Output != "[REDACTED]" || log.String() != "[REDACTED]" {
		t.Fatalf("secret was not redacted: result=%+v log=%q", result, log.String())
	}
}

func TestRedactOutputIncludesShortAndOverlappingSecrets(t *testing.T) {
	got := redactOutput("abc-a-xy-A", []string{"", "a", "abc", "xy", "A", "abc"})
	want := "[REDACTED]-[REDACTED]-[REDACTED]-[REDACTED]"
	if got != want {
		t.Fatalf("redactOutput() = %q, want %q", got, want)
	}
}

func TestTrustedDeveloperDirectoryPreservesExplicitHostValue(t *testing.T) {
	environment := []string{"PATH=/usr/bin", "DEVELOPER_DIR=/trusted/Xcode"}
	got := addTrustedDeveloperDirectory(environment)
	if value := environmentMap(got)["DEVELOPER_DIR"]; value != "/trusted/Xcode" {
		t.Fatalf("DEVELOPER_DIR = %q, want explicit trusted value", value)
	}
}
