package engine

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalSandboxPathResolvesExistingPrefixForNewFile(t *testing.T) {
	root := t.TempDir()
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	got := canonicalSandboxPath(filepath.Join(root, "not-created", "output"))
	want := filepath.Join(wantRoot, "not-created", "output")
	if got != want {
		t.Fatalf("canonicalSandboxPath() = %q, want %q", got, want)
	}
}

func TestShellInvocationWrapsEnabledMacOSSandbox(t *testing.T) {
	request := sandboxTestRequest()
	lookupName := ""
	executable, arguments, err := shellInvocation(request, func(name string) (string, error) {
		lookupName = name
		return "/usr/bin/sandbox-exec", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if lookupName != macOSSandboxExecutable || executable != macOSSandboxExecutable {
		t.Fatalf("lookup=%q executable=%q", lookupName, executable)
	}
	if len(arguments) != 5 || arguments[0] != "-p" || arguments[2] != "/bin/zsh" || arguments[3] != "-lc" || arguments[4] != "npm test" {
		t.Fatalf("unexpected sandbox arguments: %#v", arguments)
	}
	if !strings.Contains(arguments[1], "(deny network*)") {
		t.Fatalf("default profile does not deny network:\n%s", arguments[1])
	}
}

func TestMacOSSandboxProfileScopesFilesAndImportsSystemRules(t *testing.T) {
	request := sandboxTestRequest()
	profile, err := macOSSandboxProfile(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"(deny default)",
		"(import \"system.sb\")",
		"(allow process-fork)",
		"(allow process-exec)",
		"(allow signal (target same-sandbox))",
		"(deny network*)",
		"(literal \"/work/project\")",
		"(literal \"/isolated\")",
		"(literal \"/toolchains/go\")",
		"(literal \"/toolchains/bin\")",
		"(literal \"/Applications/Xcode.app/Contents\")",
		"(literal \"/Applications/Xcode.app/Contents/Developer\")",
		"(literal \"/private/tmp/xcrun_db\")",
		"(literal \"/repo/.git\")",
		"(literal \"/shared/build\")",
	} {
		if !strings.Contains(profile, expected) {
			t.Errorf("profile missing %q:\n%s", expected, profile)
		}
	}
	if strings.Contains(profile, "(allow process*)") {
		t.Fatalf("profile grants broad process access:\n%s", profile)
	}
	if !strings.Contains(profile, "(deny file-write*") || !strings.Contains(profile, "(literal \"/work/project/.git\")") {
		t.Fatalf("profile does not protect the worktree Git control path:\n%s", profile)
	}
	metadataStart := strings.Index(profile, "(allow file-read-metadata")
	writeStart := strings.Index(profile, "(allow file-write*")
	if metadataStart < 0 || writeStart < metadataStart {
		t.Fatalf("profile is missing ancestor metadata rule:\n%s", profile)
	}
	metadataRule := profile[metadataStart:writeStart]
	for _, ancestor := range []string{"/", "/Applications", "/toolchains"} {
		if !strings.Contains(metadataRule, "(literal \""+ancestor+"\")") {
			t.Errorf("metadata rule missing ancestor %q:\n%s", ancestor, metadataRule)
		}
	}
	if strings.Contains(metadataRule, "(subpath \"/Users\")") {
		t.Fatalf("metadata traversal widened to a subtree:\n%s", metadataRule)
	}

	readRule := profile[strings.Index(profile, "(allow file-read*"):strings.Index(profile, "(allow file-write*")]
	writeRule := profile[strings.Index(profile, "(allow file-write*"):]
	if !strings.Contains(readRule, "\"/repo/.git\"") || strings.Contains(writeRule, "\"/repo/.git\"") {
		t.Fatalf("read-only path permissions are incorrect:\n%s", profile)
	}
	for _, writable := range []string{"/work/project", "/isolated", "/shared/build"} {
		if !strings.Contains(writeRule, "\""+writable+"\"") {
			t.Errorf("write rule missing %q:\n%s", writable, writeRule)
		}
	}
}

func TestMacOSSandboxProfileIgnoresUntrustedEnvironmentPaths(t *testing.T) {
	request := sandboxTestRequest()
	request.Environment = []string{
		"PATH=/Users/victim/bin",
		"HOME=/Users/victim",
		"GOCACHE=/Users/victim/cache",
		"GOROOT=/Users/victim/go",
	}
	profile, err := macOSSandboxProfile(request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(profile, "/Users/victim") {
		t.Fatalf("untrusted environment expanded sandbox authority:\n%s", profile)
	}
	if !strings.Contains(profile, "/toolchains/bin") || !strings.Contains(profile, "/toolchains/go") {
		t.Fatalf("trusted toolchain paths are missing:\n%s", profile)
	}
}

func TestMacOSSandboxProfileDoesNotExposeTrustedPathParents(t *testing.T) {
	request := sandboxTestRequest()
	request.TrustedEnvironment = []string{"PATH=/Users/victim/bin"}
	profile, err := macOSSandboxProfile(request)
	if err != nil {
		t.Fatal(err)
	}
	readStart := strings.Index(profile, "(allow file-read*")
	metadataStart := strings.Index(profile, "(allow file-read-metadata")
	if readStart < 0 || metadataStart < readStart {
		t.Fatalf("profile is missing read rules:\n%s", profile)
	}
	readRule := profile[readStart:metadataStart]
	if !strings.Contains(readRule, "\"/Users/victim/bin\"") {
		t.Fatalf("trusted PATH directory is missing:\n%s", readRule)
	}
	if strings.Contains(readRule, "(literal \"/Users/victim\")") || strings.Contains(readRule, "(subpath \"/Users/victim\")") {
		t.Fatalf("trusted PATH exposed its parent directory:\n%s", readRule)
	}
}

func TestMacOSSandboxProfileAllowsNetworkOnlyWhenRequested(t *testing.T) {
	request := sandboxTestRequest()
	request.Sandbox.AllowNetwork = true
	profile, err := macOSSandboxProfile(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profile, "(allow network*)") || strings.Contains(profile, "(deny network*)") {
		t.Fatalf("network-enabled profile is incorrect:\n%s", profile)
	}
}

func TestShellInvocationFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		request shellInvocationRequest
		lookup  executableLookup
		want    string
	}{
		{
			name: "unsupported operating system", request: func() shellInvocationRequest {
				request := sandboxTestRequest()
				request.GOOS = "linux"
				return request
			}(), lookup: func(string) (string, error) { return "/usr/bin/sandbox-exec", nil }, want: "unsupported on linux",
		},
		{
			name: "missing binary", request: sandboxTestRequest(),
			lookup: func(string) (string, error) { return "", errors.New("not found") }, want: "sandbox-exec is unavailable",
		},
		{
			name: "non-absolute binary", request: sandboxTestRequest(),
			lookup: func(string) (string, error) { return "sandbox-exec", nil }, want: "non-absolute path",
		},
		{
			name: "relative explicit path", request: func() shellInvocationRequest {
				request := sandboxTestRequest()
				request.Sandbox.WritablePaths = []string{"relative/cache"}
				return request
			}(), lookup: func(string) (string, error) { return "/usr/bin/sandbox-exec", nil }, want: "must be absolute",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			executable, arguments, err := shellInvocation(test.request, test.lookup)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("executable=%q arguments=%#v err=%v, want error containing %q", executable, arguments, err, test.want)
			}
			if executable != "" || arguments != nil {
				t.Fatalf("failed-open invocation: executable=%q arguments=%#v", executable, arguments)
			}
		})
	}
}

func TestShellInvocationLeavesDisabledStepsUnwrapped(t *testing.T) {
	request := sandboxTestRequest()
	request.Sandbox = SandboxPolicy{}
	executable, arguments, err := shellInvocation(request, func(string) (string, error) {
		t.Fatal("disabled sandbox performed executable lookup")
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if executable != "/bin/zsh" || !reflect.DeepEqual(arguments, []string{"-lc", "npm test"}) {
		t.Fatalf("executable=%q arguments=%#v", executable, arguments)
	}
}

func sandboxTestRequest() shellInvocationRequest {
	return shellInvocationRequest{
		GOOS:             "darwin",
		Shell:            "/bin/zsh",
		Command:          "npm test",
		WorkingDirectory: "/work/project",
		Environment: []string{
			"PATH=/Users/victim/bin",
			"HOME=/isolated/home",
			"TMPDIR=/isolated/tmp",
			"XDG_CACHE_HOME=/isolated/cache",
			"GOCACHE=/cache/go-build",
			"GOROOT=/toolchains/go",
		},
		TrustedEnvironment: []string{
			"PATH=/toolchains/bin:/usr/bin",
			"GOROOT=/toolchains/go",
			"DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer",
			"RELEASEPLANE_XCRUN_CACHE_PATH=/private/tmp/xcrun_db",
		},
		Sandbox: SandboxPolicy{
			Enabled:       true,
			ReadOnlyPaths: []string{"/repo/.git"},
			WritablePaths: []string{"/isolated", "/shared/build"},
		},
	}
}
