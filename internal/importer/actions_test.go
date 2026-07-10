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
      - uses: actions/setup-node@v4
        with: {node-version: 24}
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
	for _, check := range result.Manifest.Pipeline.Checks {
		if !check.Network {
			t.Fatalf("imported workflow check %q is offline; hosted-runner parity requires network access", check.ID)
		}
	}
	joined, _ := json.Marshal(result.Report.Issues)
	for _, expected := range []string{"matrix", "action", "deployment"} {
		if !strings.Contains(string(joined), expected) {
			t.Fatalf("issues %s missing %s", joined, expected)
		}
	}
}

func TestSkipsConditionalJobsAndTreatsCheckoutAsBuiltIn(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `on:
  schedule:
    - cron: '0 12 * * *'
jobs:
  conditional-tests:
    if: github.event_name == 'workflow_dispatch'
    steps:
      - uses: actions/checkout@v4
      - run: npm test
  ordinary:
    steps:
      - uses: actions/checkout@v4
      - run: npm run lint
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Pipeline.Checks) != 1 || result.Manifest.Pipeline.Checks[0].Run != "npm run lint" {
		t.Fatalf("checks = %#v", result.Manifest.Pipeline.Checks)
	}
	issues, _ := json.Marshal(result.Report.Issues)
	if !strings.Contains(string(issues), "condition") || !strings.Contains(string(issues), "schedule") || strings.Contains(string(issues), "actions/checkout") {
		t.Fatalf("issues = %s", issues)
	}
}

func TestImportsLiteralEnvironmentAndPreservesSharedSetupDependency(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `name: CI
jobs:
  alpha:
    env:
      CI: true
      NODE_VERSION: 24
      SHARED: job
      MATRIX_VALUE: ${{ matrix.node }}
      RELEASEPLANE_DEPLOY_SHA: forged
    steps:
      - name: Install
        run: npm ci
        env:
          SHARED: step
          FEATURE_FLAG: enabled
          API_TOKEN: ${{ secrets.API_TOKEN }}
      - name: Test
        run: npm test
  beta:
    env:
      CI: true
      NODE_VERSION: 24
      SHARED: step
    steps:
      - name: Install again
        run: npm ci
        env:
          FEATURE_FLAG: enabled
      - name: Lint
        run: npm run lint
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	checks := result.Manifest.Pipeline.Checks
	if len(checks) != 4 {
		t.Fatalf("checks = %#v, want serialized setup/test pairs", checks)
	}
	setup, test, secondSetup, lint := checks[0], checks[1], checks[2], checks[3]
	wantSetupEnvironment := map[string]string{
		"CI": "true", "NODE_VERSION": "24", "SHARED": "step", "FEATURE_FLAG": "enabled",
	}
	if !equalStringMaps(setup.Env, wantSetupEnvironment) {
		t.Fatalf("setup.Env = %#v, want %#v", setup.Env, wantSetupEnvironment)
	}
	if got := test.Env["SHARED"]; got != "job" {
		t.Fatalf("test.Env[SHARED] = %q, want job", got)
	}
	if _, exists := setup.Env["API_TOKEN"]; exists {
		t.Fatalf("expression environment was imported: %#v", setup.Env)
	}
	if _, exists := test.Env["MATRIX_VALUE"]; exists {
		t.Fatalf("job expression environment was imported: %#v", test.Env)
	}
	if len(test.Needs) != 1 || test.Needs[0] != setup.ID {
		t.Fatalf("test.Needs = %#v, want shared setup %q", test.Needs, setup.ID)
	}
	if len(secondSetup.Needs) != 1 || secondSetup.Needs[0] != test.ID {
		t.Fatalf("secondSetup.Needs = %#v, want serialized dependency %q", secondSetup.Needs, test.ID)
	}
	if len(lint.Needs) != 1 || lint.Needs[0] != secondSetup.ID {
		t.Fatalf("lint.Needs = %#v, want second setup %q", lint.Needs, secondSetup.ID)
	}
	for _, check := range checks {
		if !check.Network {
			t.Errorf("check %q did not preserve hosted-runner network access", check.ID)
		}
	}

	issues, _ := json.Marshal(result.Report.Issues)
	for _, expectedPath := range []string{
		"jobs.alpha.env.MATRIX_VALUE",
		"jobs.alpha.env.RELEASEPLANE_DEPLOY_SHA",
		"jobs.alpha.steps[0].env.API_TOKEN",
	} {
		if !strings.Contains(string(issues), expectedPath) {
			t.Errorf("issues %s missing %s", issues, expectedPath)
		}
	}
	if !strings.Contains(string(issues), "parallelism") {
		t.Errorf("issues %s missing serialization notice", issues)
	}
}

func TestDoesNotDeduplicateSameCommandWithDifferentEnvironment(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `jobs:
  alpha:
    steps:
      - run: npm test
        env: {MODE: unit}
  beta:
    steps:
      - run: npm test
        env: {MODE: integration}
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Pipeline.Checks) != 2 {
		t.Fatalf("checks = %#v, want environment-distinct commands preserved", result.Manifest.Pipeline.Checks)
	}
}

func TestDoesNotDeduplicateARepeatedCommandWhenSequenceWouldBeLost(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `jobs:
  test:
    steps:
      - {name: Setup, run: npm ci}
      - {name: Test, run: npm test}
      - {name: Reset, run: npm ci}
      - {name: Build, run: npm run build}
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	checks := result.Manifest.Pipeline.Checks
	if len(checks) != 4 {
		t.Fatalf("checks = %#v, want repeated command retained to preserve ordering", checks)
	}
	for index := 1; index < len(checks); index++ {
		if len(checks[index].Needs) != 1 || checks[index].Needs[0] != checks[index-1].ID {
			t.Fatalf("checks[%d].Needs = %#v, want %q", index, checks[index].Needs, checks[index-1].ID)
		}
	}
}

func TestReportsBehaviorChangingWorkflowSemantics(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `env:
  CI: true
permissions: read-all
concurrency: ci-${{ github.ref }}
jobs:
  custom-defaults:
    defaults:
      run:
        working-directory: web
    steps:
      - run: npm test
  test:
    needs: custom-defaults
    permissions:
      contents: read
    concurrency: unit-tests
    timeout-minutes: 20
    continue-on-error: false
    steps:
      - run: npm run shell-check
        shell: bash
      - run: npm run nested
        working-directory: packages/api
      - run: npm test
        timeout-minutes: 10
        continue-on-error: true
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "semantics.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Pipeline.Checks) != 1 || result.Manifest.Pipeline.Checks[0].Run != "npm test" {
		t.Fatalf("checks = %#v, want only the command without unsupported execution context", result.Manifest.Pipeline.Checks)
	}
	if got := result.Manifest.Pipeline.Checks[0].Env["CI"]; got != "true" {
		t.Fatalf("top-level environment CI = %q, want true", got)
	}
	issues, _ := json.Marshal(result.Report.Issues)
	for _, expected := range []string{
		`"feature":"permissions"`,
		`"feature":"concurrency"`,
		`"feature":"job-dependencies"`,
		`"feature":"timeout"`,
		`"feature":"continue-on-error"`,
		`"feature":"working-directory"`,
		`"feature":"shell"`,
	} {
		if !strings.Contains(string(issues), expected) {
			t.Errorf("issues %s missing %s", issues, expected)
		}
	}
}

func TestWorkflowRunDefaultsPreventUnsafeApproximateImport(t *testing.T) {
	repository := t.TempDir()
	runGit(t, repository, "init", "-q", "-b", "main")
	workflowDirectory := filepath.Join(repository, ".github", "workflows")
	if err := os.MkdirAll(workflowDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	workflow := `defaults:
  run:
    shell: bash
    working-directory: app
jobs:
  test:
    steps:
      - run: npm test
`
	if err := os.WriteFile(filepath.Join(workflowDirectory, "defaults.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := FromRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Pipeline.Checks) != 1 || result.Manifest.Pipeline.Checks[0].ID != "git-diff-check" {
		t.Fatalf("checks = %#v, want safe fallback only", result.Manifest.Pipeline.Checks)
	}
	issues, _ := json.Marshal(result.Report.Issues)
	for _, expectedPath := range []string{"defaults.run.shell", "defaults.run.working-directory"} {
		if !strings.Contains(string(issues), expectedPath) {
			t.Errorf("issues %s missing %s", issues, expectedPath)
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

type recordedOutput struct{ output []byte }

func (r recordedOutput) Output() ([]byte, error) { return r.output, nil }

func TestGitInspectionDisablesHooksAndFSMonitor(t *testing.T) {
	previous := execCommand
	defer func() { execCommand = previous }()
	var gotName string
	var gotArguments []string
	execCommand = func(name string, arguments ...string) commandOutput {
		gotName = name
		gotArguments = append([]string{}, arguments...)
		return recordedOutput{output: []byte("git@example.test:owner/repo.git\n")}
	}
	if _, err := gitRemote("/repo"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(gotArguments, " ")
	if gotName != "git" || !strings.Contains(joined, "-c core.hooksPath=/dev/null") || !strings.Contains(joined, "-c core.fsmonitor=false") {
		t.Fatalf("unguarded importer Git command: %s %s", gotName, joined)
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

func equalStringMaps(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range right {
		if left[key] != value {
			return false
		}
	}
	return true
}
