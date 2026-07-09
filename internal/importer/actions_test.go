package importer

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportsPortableActionsCommandsAndReportsGaps(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	runGit(t, repository, "remote", "add", "origin", "git@github.com:owner/example-service.git")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `name: CI
jobs:
  test:
    name: Test
    strategy:
      matrix:
        node: [22, 24]
    steps:
      - uses: actions/checkout@v4
      - name: Install
        run: npm ci
      - name: Test
        run: npm test
  deploy-production:
    steps:
      - run: ./deploy.sh
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if result.Manifest.Project.Forge != "github" || result.Manifest.Project.DefaultBranch != "main" {
		t.Fatalf("project = %+v", result.Manifest.Project)
	}
	if len(result.Manifest.Pipeline.Checks) != 2 || result.Manifest.Pipeline.Checks[1].Needs[0] != result.Manifest.Pipeline.Checks[0].ID {
		t.Fatalf("checks = %+v", result.Manifest.Pipeline.Checks)
	}
	joined, _ := json.Marshal(result.Report.Issues)
	for _, expected := range []string{"matrix", "action", "deployment"} {
		if !strings.Contains(string(joined), expected) {
			t.Fatalf("issues %s missing %s", joined, expected)
		}
	}
}

func TestFallsBackToPackageScriptsAndWritesFiles(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repository, "package.json"), []byte(`{"name":"sample","scripts":{"lint":"eslint .","test":"vitest run"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Pipeline.Checks) != 2 {
		t.Fatalf("checks = %+v", result.Manifest.Pipeline.Checks)
	}
	manifestPath, reportPath, err := Write(repository, result, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{manifestPath, reportPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := Write(repository, result, false); err == nil {
		t.Fatal("expected existing manifest protection")
	}
}

func runGit(t *testing.T, directory string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = directory
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git failed: %v\n%s", err, output)
	}
}
