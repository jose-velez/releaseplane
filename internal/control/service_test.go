package control

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/releaseplane/releaseplane/internal/agent"
	"github.com/releaseplane/releaseplane/internal/config"
	"github.com/releaseplane/releaseplane/internal/engine"
	"github.com/releaseplane/releaseplane/internal/store"
	"github.com/releaseplane/releaseplane/internal/worktree"
)

func TestRegisterAndValidateProjectEndToEnd(t *testing.T) {
	repository := fixtureRepository(t, "printf validation-ok")
	service, database := fixtureService(t)

	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	if completed.BaseSHA == "" || completed.HeadSHA == "" || completed.TestedTreeSHA == "" {
		t.Fatalf("missing provenance: %+v", completed)
	}
	steps, err := database.ListSteps(context.Background(), completed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].Status != store.StepStatusSucceeded {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestFailedCheckBlocksRun(t *testing.T) {
	repository := fixtureRepository(t, "printf broken; exit 9")
	service, database := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	run, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, run.ID)
	if completed.Status != store.RunStatusFailed {
		t.Fatalf("status = %s, error = %s", completed.Status, completed.ErrorMessage)
	}
	if completed.TestedTreeSHA != "" {
		t.Fatalf("failed validation must not produce tested tree: %s", completed.TestedTreeSHA)
	}
}

func TestChangedManifestRequiresReapproval(t *testing.T) {
	repository := fixtureRepository(t, "true")
	service, _ := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	file, err := os.OpenFile(manifestPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("\n# changed\n")
	_ = file.Close()
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "-qm", "change manifest")
	if _, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"}); err == nil {
		t.Fatal("expected changed manifest to require approval")
	}
}

func TestBlockingReviewIsRepairedAndFreshlyReviewed(t *testing.T) {
	repository := fixtureRepository(t, "test -f repair.txt")
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "provider: none", "provider: codex\n    maxRepairIterations: 2", 1))
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".")
	runCommand(t, repository, "git", "commit", "--amend", "--no-edit", "-q")

	service, database := fixtureService(t)
	reviewer := &sequenceReviewer{}
	repairer := &fileRepairer{}
	service.Reviewer = reviewer
	service.Repairer = repairer
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	if reviewer.calls != 2 || repairer.calls != 1 {
		t.Fatalf("review calls=%d repair calls=%d", reviewer.calls, repairer.calls)
	}
	if completed.HeadSHA == completed.BaseSHA {
		t.Fatal("repair commit did not update reviewed head")
	}
}

func TestRuntimeCommandIsolatesDockerAndCompose(t *testing.T) {
	docker := runtimeCommand(config.Step{ID: "tests", Run: "npm test", Runtime: config.RuntimeDocker, Image: "node:24-alpine"}, "/tmp/project with space", "run_123", map[string]string{"RELEASEPLANE_DEPLOY_SHA": "abc"})
	for _, expected := range []string{"docker run --rm", "node:24-alpine", "'/tmp/project with space:/workspace'", "'npm test'"} {
		if !strings.Contains(docker, expected) {
			t.Fatalf("docker command %q missing %q", docker, expected)
		}
	}
	compose := runtimeCommand(config.Step{ID: "smoke", Run: "npm run smoke", Runtime: config.RuntimeCompose, ComposeService: "api"}, "/tmp/project", "run_123", nil)
	if !strings.Contains(compose, "docker compose") || !strings.Contains(compose, "'api'") {
		t.Fatalf("unexpected compose command %q", compose)
	}
}

func TestQueuedRunUsesApprovedManifestAndFrozenHead(t *testing.T) {
	repository := fixtureRepository(t, "true")
	root := t.TempDir()
	database, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	scheduler := engine.NewScheduler(1)
	blockStarted := make(chan struct{})
	releaseBlock := make(chan struct{})
	blockDone := make(chan error, 1)
	go func() {
		blockDone <- scheduler.Execute(context.Background(), engine.Job{ProjectID: "blocker", Weight: 1, Run: func(context.Context) error {
			close(blockStarted)
			<-releaseBlock
			return nil
		}})
	}()
	<-blockStarted
	service := NewService(database, scheduler, worktree.Manager{Root: filepath.Join(root, "worktrees")}, filepath.Join(root, "runs"))
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "unapproved-command-ran")
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "run: true", "run: touch "+marker, 1))
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "-qm", "unapproved manifest replacement")
	close(releaseBlock)
	if err := <-blockDone; err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("queued run executed replaced manifest command: %v", err)
	}
}

type sequenceReviewer struct{ calls int }

func (r *sequenceReviewer) Review(_ context.Context, _ agent.ReviewRequest) (agent.ReviewReport, error) {
	r.calls++
	if r.calls == 1 {
		return agent.ReviewReport{Summary: "blocking", Findings: []agent.Finding{{Severity: agent.SeverityHigh, Title: "Missing repair", Body: "repair.txt is required", Confidence: 1, Blocking: true}}}, nil
	}
	return agent.ReviewReport{Summary: "clean", Findings: []agent.Finding{}}, nil
}

type fileRepairer struct{ calls int }

func (r *fileRepairer) Repair(_ context.Context, request agent.RepairRequest) error {
	r.calls++
	return os.WriteFile(filepath.Join(request.Repository, "repair.txt"), []byte("repaired\n"), 0o600)
}

func fixtureService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	service := NewService(database, engine.NewScheduler(2), worktree.Manager{Root: filepath.Join(root, "worktrees")}, filepath.Join(root, "runs"))
	return service, database
}

func fixtureRepository(t *testing.T, checkCommand string) string {
	t.Helper()
	repository := t.TempDir()
	runCommand(t, repository, "git", "init", "-q", "-b", "main")
	runCommand(t, repository, "git", "config", "user.email", "releaseplane@example.invalid")
	runCommand(t, repository, "git", "config", "user.name", "ReleasePlane Test")
	if err := os.MkdirAll(filepath.Join(repository, ".releaseplane"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `version: 1
project:
  id: fixture-project
  name: Fixture Project
  defaultBranch: main
  forge: local
pipeline:
  review:
    provider: none
  checks:
    - id: test
      name: Test
      run: ` + checkCommand + `
      timeoutSeconds: 10
policy:
  autonomy: validate
  resourceWeight: 1
  requireCleanTree: true
`
	if err := os.WriteFile(filepath.Join(repository, ".releaseplane", "project.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".")
	runCommand(t, repository, "git", "commit", "-qm", "fixture")
	return repository
}

func runCommand(t *testing.T, directory, command string, arguments ...string) {
	t.Helper()
	cmd := exec.Command(command, arguments...)
	cmd.Dir = directory
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s", command, err, output)
	}
}

func waitForRun(t *testing.T, database *store.Store, runID string) store.Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err := database.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status.IsTerminal() {
			return run
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for run")
	return store.Run{}
}
