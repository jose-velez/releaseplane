package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseValidManifest(t *testing.T) {
	t.Parallel()

	manifest, err := Parse([]byte(`
version: 1
project:
  id: release-plane
  name: Release Plane
  defaultBranch: trunk
  forge: github
pipeline:
  review:
    provider: codex
    maxRepairIterations: 2
  checks:
    - id: lint
      name: Lint
      run: npm run lint
      runtime: host
      timeoutSeconds: 60
      required: true
    - id: test_all
      run: npm test
      needs: [lint]
      runtime: docker
      image: node:24-alpine
      timeoutSeconds: 900
      required: false
deployments:
  production:
    adapter: ssh-systemd
    run: ./scripts/deploy.sh
    approval: always
    verify:
      - id: health
        run: curl -fsS https://example.test/health
      - id: smoke
        run: ./scripts/smoke.sh
        needs: [health]
        runtime: compose
        composeService: app
policy:
  autonomy: prepare
  resourceWeight: 4
  requireCleanTree: false
`))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if manifest.Version != 1 {
		t.Fatalf("Version = %d, want 1", manifest.Version)
	}
	if manifest.Project.ID != "release-plane" || manifest.Project.Name != "Release Plane" {
		t.Fatalf("Project = %#v", manifest.Project)
	}
	if manifest.Project.DefaultBranch != "trunk" || manifest.Project.Forge != ForgeGitHub {
		t.Fatalf("Project branch/forge = %#v", manifest.Project)
	}
	if manifest.Pipeline.Review == nil {
		t.Fatal("Pipeline.Review is nil")
	}
	if got := *manifest.Pipeline.Review; got.Provider != ReviewProviderCodex || got.MaxRepairIterations != 2 {
		t.Fatalf("Pipeline.Review = %#v", got)
	}
	if got := manifest.Pipeline.Checks; len(got) != 2 {
		t.Fatalf("len(Checks) = %d, want 2", len(got))
	} else {
		if !reflect.DeepEqual(got[1].Needs, []string{"lint"}) {
			t.Fatalf("Checks[1].Needs = %#v", got[1].Needs)
		}
		if got[1].Required {
			t.Fatal("Checks[1].Required = true, want false")
		}
	}

	production, ok := manifest.Deployments["production"]
	if !ok {
		t.Fatal("production deployment missing")
	}
	if production.Adapter != DeploymentAdapterSSHSystemd || production.Approval != ApprovalAlways {
		t.Fatalf("production = %#v", production)
	}
	if len(production.Verify) != 2 || production.Verify[1].Runtime != RuntimeCompose {
		t.Fatalf("production.Verify = %#v", production.Verify)
	}
	if manifest.Policy.Autonomy != AutonomyPrepare || manifest.Policy.ResourceWeight != 4 || manifest.Policy.RequireCleanTree {
		t.Fatalf("Policy = %#v", manifest.Policy)
	}
}

func TestParseAppliesDefaults(t *testing.T) {
	t.Parallel()

	manifest, err := Parse([]byte(`
version: 1
project:
  id: default-test
  name: Defaults
pipeline:
  review:
    provider: codex
  checks:
    - id: test
      run: go test ./...
deployments:
  production:
    adapter: command
    run: ./deploy
`))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if manifest.Project.DefaultBranch != "main" {
		t.Errorf("DefaultBranch = %q, want main", manifest.Project.DefaultBranch)
	}
	if manifest.Project.Forge != ForgeLocal {
		t.Errorf("Forge = %q, want %q", manifest.Project.Forge, ForgeLocal)
	}
	if manifest.Pipeline.Review == nil ||
		manifest.Pipeline.Review.Provider != ReviewProviderCodex ||
		manifest.Pipeline.Review.MaxRepairIterations != 3 {
		t.Errorf("Review = %#v, want maxRepairIterations=3", manifest.Pipeline.Review)
	}
	step := manifest.Pipeline.Checks[0]
	if step.Runtime != RuntimeHost || step.TimeoutSeconds != 1800 || !step.Required {
		t.Errorf("defaulted Step = %#v", step)
	}
	if got := manifest.Deployments["production"].Approval; got != ApprovalPolicy {
		t.Errorf("Approval = %q, want %q", got, ApprovalPolicy)
	}
	if manifest.Policy.Autonomy != AutonomyShip || manifest.Policy.ResourceWeight != 1 || !manifest.Policy.RequireCleanTree {
		t.Errorf("defaulted Policy = %#v", manifest.Policy)
	}
}

func TestParseAllowsExplicitEmptyChecks(t *testing.T) {
	t.Parallel()

	manifest, err := Parse([]byte(`
version: 1
project:
  id: no-checks
  name: No checks
pipeline:
  checks: []
`))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if manifest.Pipeline.Checks == nil || len(manifest.Pipeline.Checks) != 0 {
		t.Fatalf("Checks = %#v, want non-nil empty slice", manifest.Pipeline.Checks)
	}
	if manifest.Pipeline.Review != nil {
		t.Fatalf("Review = %#v, want nil", manifest.Pipeline.Review)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"top level": `
version: 1
project: {id: unknown-field, name: Unknown}
pipeline: {checks: []}
surprise: true
`,
		"nested": `
version: 1
project:
  id: unknown-nested
  name: Unknown
  branch: main
pipeline: {checks: []}
`,
	}
	for name, input := range tests {
		name, input := name, input
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(input))
			if err == nil {
				t.Fatal("Parse() error = nil, want unknown-field error")
			}
			if !strings.Contains(err.Error(), "field") || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("Parse() error = %q, want actionable unknown-field message", err)
			}
		})
	}
}

func TestParseRejectsInvalidDocumentStructure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: "document is empty"},
		{name: "multiple documents", input: "version: 1\n---\nversion: 1\n", want: "multiple YAML documents"},
		{name: "duplicate key", input: "version: 1\nversion: 1\n", want: "mapping key \"version\" already defined"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assertParseErrorContains(t, test.input, test.want)
		})
	}
}

func TestParseValidatesProjectFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		id   string
		want string
	}{
		{name: "one character", id: "a", want: "project.id"},
		{name: "uppercase", id: "Bad-id", want: "project.id"},
		{name: "underscore", id: "bad_id", want: "project.id"},
		{name: "leading hyphen", id: "-bad", want: "project.id"},
		{name: "too long", id: strings.Repeat("a", 64), want: "project.id"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			input := `
version: 1
project:
  id: ` + test.id + `
  name: Example
pipeline:
  checks: []
`
			assertParseErrorContains(t, input, test.want)
		})
	}
}

func TestParseReportsMissingRequiredFields(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte("version: 1\n"))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{"project.id", "project.name", "pipeline.checks"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestParseValidatesStepFields(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project: {id: bad-steps, name: Bad steps}
pipeline:
  checks:
    - id: bad.step
      run: "   "
      runtime: vm
      timeoutSeconds: 0
`
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{"pipeline.checks[0].id", ".run", ".runtime", ".timeoutSeconds"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestParseRejectsDuplicateStepsAndNeeds(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project: {id: duplicates, name: Duplicates}
pipeline:
  checks:
    - id: build
      run: make build
    - id: build
      run: make build-again
      needs: [missing, missing]
`
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{"duplicate step ID \"build\"", "duplicate dependency \"missing\"", "references unknown step \"missing\""} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestParseRejectsCheckDependencyCycle(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project: {id: cycle-checks, name: Cycle}
pipeline:
  checks:
    - id: build
      run: make build
      needs: [test]
    - id: test
      run: make test
      needs: [package]
    - id: package
      run: make package
      needs: [build]
`
	assertParseErrorContains(t, input, "dependency cycle detected: build -> test -> package -> build")
}

func TestParseRejectsDeploymentVerificationCycle(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project: {id: cycle-verify, name: Cycle}
pipeline: {checks: []}
deployments:
  production:
    adapter: command
    run: ./deploy
    verify:
      - id: health
        run: ./health
        needs: [smoke]
      - id: smoke
        run: ./smoke
        needs: [health]
`
	assertParseErrorContains(t, input, `deployments["production"].verify: dependency cycle detected`)
}

func TestParseRequiresAdapterSpecificDeploymentFields(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project: {id: bad-deploys, name: Deployments}
pipeline: {checks: []}
deployments:
  command:
    adapter: command
  ssh:
    adapter: ssh-systemd
  cloudflare:
    adapter: cloudflare-wrangler
  hook:
    adapter: webhook
`
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{
		`deployments["command"].run`,
		`deployments["ssh"].run`,
		`deployments["cloudflare"].run`,
		`deployments["hook"].url`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestParseValidatesEnumsAndBounds(t *testing.T) {
	t.Parallel()

	input := `
version: 2
project:
  id: invalid-values
  name: Invalid
  forge: gitlab
pipeline:
  review:
    provider: robot
    maxRepairIterations: 11
  checks: []
deployments:
  production:
    adapter: spaceship
    approval: sometimes
policy:
  autonomy: reckless
  resourceWeight: 9
`
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{
		"version", "project.forge", "pipeline.review.provider", "maxRepairIterations",
		"unsupported adapter", "approval", "policy.autonomy", "policy.resourceWeight",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestParseRejectsExplicitEmptyEnumValues(t *testing.T) {
	t.Parallel()

	input := `
version: 1
project:
  id: empty-enums
  name: Empty enums
  forge: ""
pipeline:
  review:
    provider: ""
  checks:
    - id: test
      run: make test
      runtime: ""
deployments:
  production:
    adapter: command
    run: ./deploy
    approval: ""
policy:
  autonomy: ""
`
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatal("Parse() error = nil")
	}
	for _, want := range []string{
		"project.forge", "pipeline.review.provider", "pipeline.checks[0].runtime",
		"approval", "policy.autonomy",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse() error = %q, want %q", err, want)
		}
	}
}

func TestLoadAndManifestPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	path := ManifestPath(root)
	wantPath := filepath.Join(root, ".releaseplane", "project.yaml")
	if path != wantPath {
		t.Fatalf("ManifestPath() = %q, want %q", path, wantPath)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`
version: 1
project: {id: loaded-project, name: Loaded}
pipeline: {checks: []}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	manifest, err := Load(root)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if manifest.Project.ID != "loaded-project" {
		t.Fatalf("Project.ID = %q", manifest.Project.ID)
	}
}

func TestLoadFileWrapsPathInErrors(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.yaml")
	_, err := LoadFile(path)
	if err == nil {
		t.Fatal("LoadFile() error = nil")
	}
	if !strings.Contains(err.Error(), path) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LoadFile() error = %q, want path and os.ErrNotExist", err)
	}
}

func TestValidateNil(t *testing.T) {
	t.Parallel()

	err := Validate(nil)
	var validationError *ValidationError
	if !errors.As(err, &validationError) || !strings.Contains(err.Error(), "must not be nil") {
		t.Fatalf("Validate(nil) error = %#v", err)
	}
}

func TestValidationErrorContainsAllProblems(t *testing.T) {
	t.Parallel()

	err := (&ValidationError{Problems: []string{"first", "second"}}).Error()
	if !strings.Contains(err, "first") || !strings.Contains(err, "second") {
		t.Fatalf("ValidationError.Error() = %q", err)
	}
}

func assertParseErrorContains(t *testing.T, input, want string) {
	t.Helper()
	_, err := Parse([]byte(input))
	if err == nil {
		t.Fatalf("Parse() error = nil, want error containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("Parse() error = %q, want error containing %q", err, want)
	}
}
