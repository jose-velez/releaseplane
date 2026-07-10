package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jose-velez/releaseplane/internal/agent"
	"github.com/jose-velez/releaseplane/internal/config"
	"github.com/jose-velez/releaseplane/internal/engine"
	"github.com/jose-velez/releaseplane/internal/store"
	"github.com/jose-velez/releaseplane/internal/worktree"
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

func TestValidationStepReceivesStaticEnvironment(t *testing.T) {
	repository := fixtureRepository(t, `test "$STATIC_VALUE" = expected`)
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "      timeoutSeconds: 10", "      env:\n        STATIC_VALUE: expected\n      timeoutSeconds: 10", 1))
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "--amend", "--no-edit", "-q")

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
		t.Fatalf("static step environment was not available: %+v", completed)
	}
}

func TestBuildStepEnvironmentKeepsControlPlaneProvenanceAuthoritative(t *testing.T) {
	result := buildStepEnvironment(
		map[string]string{"STATIC_VALUE": "configured", "RELEASEPLANE_DEPLOY_SHA": "forged-static"},
		map[string]string{"RELEASEPLANE_DEPLOY_SHA": "trusted-sha"},
		map[string]string{"DEPLOY_TOKEN": "secret", "RELEASEPLANE_DEPLOY_SHA": "forged-secret"},
	)
	for key, want := range map[string]string{
		"STATIC_VALUE": "configured", "RELEASEPLANE_DEPLOY_SHA": "trusted-sha", "DEPLOY_TOKEN": "secret",
	} {
		if got := result[key]; got != want {
			t.Errorf("environment[%q] = %q, want %q", key, got, want)
		}
	}
}

func TestResumeQueuedRunsExecutesDurableWork(t *testing.T) {
	repository := fixtureRepository(t, "true")
	service, database := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	manifest, digest, err := loadManifest(repository)
	if err != nil {
		t.Fatal(err)
	}
	headSHA, err := service.Worktrees.ResolveRevision(context.Background(), repository, "main")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := service.Worktrees.Identity(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	metadata := RunMetadata{
		Intent: "validate", Branch: "main", HeadSHA: headSHA,
		ManifestDigest: digest, Manifest: manifest, ManifestVersion: manifest.Version,
		RepositoryPath: identity.CanonicalPath, OriginIdentity: identity.OriginIdentity, Forge: project.Forge,
		ProjectVersion: projectVersion(project),
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "queued-before-restart"
	if _, err := database.CreateRun(context.Background(), store.Run{
		ID: runID, ProjectID: project.ID, Status: store.RunStatusQueued,
		Trigger: "restart-test", HeadSHA: headSHA, Payload: payload,
	}, buildStoreSteps(runID, metadata.Intent, metadata.Environment, manifest)...); err != nil {
		t.Fatal(err)
	}

	resumed, err := service.ResumeQueuedRuns(context.Background())
	if err != nil || resumed != 1 {
		t.Fatalf("ResumeQueuedRuns() = %d, %v", resumed, err)
	}
	completed := waitForRun(t, database, runID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("resumed run = %#v", completed)
	}
	resumed, err = service.ResumeQueuedRuns(context.Background())
	if err != nil || resumed != 0 {
		t.Fatalf("second ResumeQueuedRuns() = %d, %v", resumed, err)
	}
}

func TestShutdownCancelsAndJoinsActiveWorkers(t *testing.T) {
	repository := fixtureRepository(t, "true")
	service, database := fixtureService(t)
	executor := &cancellationExecutor{started: make(chan struct{}), finished: make(chan struct{})}
	service.Executor = executor
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-executor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never reached the executor")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	select {
	case <-executor.finished:
	default:
		t.Fatal("Shutdown returned before the worker exited")
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusCancelled {
		t.Fatalf("cancelled run = %#v", completed)
	}
	if service.start("must-not-start-after-shutdown") {
		t.Fatal("service accepted a worker after shutdown")
	}
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("second Shutdown() = %v", err)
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

func TestExternalProfileExecutesSandboxedStepWithPinnedTools(t *testing.T) {
	repository := fixtureRepositoryWithoutManifest(t)
	profilePath := fixtureExternalProfile(t, "printf external-profile", false)
	toolPath := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(toolPath, 0o700); err != nil {
		t.Fatal(err)
	}
	profileData, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	profileData = []byte(strings.Replace(string(profileData), "  forge: local", "  forge: local\n  toolPaths:\n    - "+toolPath, 1))
	profileData = []byte(strings.Replace(string(profileData), "      timeoutSeconds: 10", "      env: {}\n      timeoutSeconds: 10", 1))
	if err := os.WriteFile(profilePath, profileData, 0o600); err != nil {
		t.Fatal(err)
	}
	service, database := fixtureService(t)
	service.SandboxHostChecks = true
	capture := &capturingExecutor{}
	service.Executor = capture

	project, err := service.RegisterProjectWithProfile(context.Background(), repository, profilePath, true)
	if err != nil {
		t.Fatal(err)
	}
	var projectMetadata ProjectMetadata
	if err := json.Unmarshal(project.Payload, &projectMetadata); err != nil {
		t.Fatal(err)
	}
	canonicalProfilePath, err := filepath.EvalSymlinks(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if projectMetadata.ManifestSource != ManifestSourceLocalProfile || projectMetadata.ProfilePath != canonicalProfilePath || project.ManifestPath != canonicalProfilePath {
		t.Fatalf("external profile binding = project %#v metadata %#v", project, projectMetadata)
	}

	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	var runMetadata RunMetadata
	if err := json.Unmarshal(created.Payload, &runMetadata); err != nil {
		t.Fatal(err)
	}
	if runMetadata.ManifestSource != ManifestSourceLocalProfile || runMetadata.ProfilePath != canonicalProfilePath || runMetadata.ManifestSnapshot == "" {
		t.Fatalf("run profile snapshot = %#v", runMetadata)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	steps := capture.Steps()
	if len(steps) != 1 {
		t.Fatalf("captured steps = %#v", steps)
	}
	step := steps[0]
	if step.Command != "printf external-profile" || !step.Sandbox.Enabled {
		t.Fatalf("external profile step boundary = %#v", step)
	}
	if step.Environment["RELEASEPLANE_REPOSITORY_PATH"] != project.RepositoryPath || step.Environment["RELEASEPLANE_HEAD_SHA"] == "" {
		t.Fatalf("trusted step provenance environment = %#v", step.Environment)
	}
	if step.InheritEnvironment != nil {
		t.Fatalf("sandboxed step inherited privileged environment: %#v", step.InheritEnvironment)
	}
	if got, want := strings.Join(step.ToolPaths, ","), toolPath; got != want {
		t.Fatalf("step tool paths = %q, want %q", got, want)
	}
}

func TestChangedExternalProfileRequiresReapprovalForNewRun(t *testing.T) {
	repository := fixtureRepositoryWithoutManifest(t)
	profilePath := fixtureExternalProfile(t, "true", false)
	service, _ := fixtureService(t)
	project, err := service.RegisterProjectWithProfile(context.Background(), repository, profilePath, true)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(profilePath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("\n# changed\n")
	_ = file.Close()
	if _, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"}); err == nil || !strings.Contains(err.Error(), "new or changed") {
		t.Fatalf("CreateRun() error = %v", err)
	}
}

func TestQueuedExternalProfileUsesFrozenApprovedSnapshot(t *testing.T) {
	repository := fixtureRepositoryWithoutManifest(t)
	profilePath := fixtureExternalProfile(t, "true", false)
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
	service.SandboxHostChecks = false
	project, err := service.RegisterProjectWithProfile(context.Background(), repository, profilePath, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "replacement-profile-ran")
	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "run: true", "run: touch "+marker, 1))
	if err := os.WriteFile(profilePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"}); err == nil {
		t.Fatal("changed profile created a new run without reapproval")
	}
	close(releaseBlock)
	if err := <-blockDone; err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("queued run executed replacement profile: %v", err)
	}
}

func TestManifestTrustBoundary(t *testing.T) {
	if got := normalizedManifestSource(""); got != ManifestSourceRepository {
		t.Fatalf("legacy manifest source = %q", got)
	}
	repository := fixtureRepository(t, "true")
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "run: true", "run: true\n      trusted: true", 1))
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "--amend", "--no-edit", "-q")
	service, _ := fixtureService(t)
	if _, err := service.RegisterProject(context.Background(), repository, true); err == nil || !strings.Contains(err.Error(), "deployment verification") {
		t.Fatalf("repository trusted step registration error = %v", err)
	}

	profileRepository := fixtureRepositoryWithoutManifest(t)
	profilePath := fixtureExternalProfile(t, "true", true)
	profileData, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	profileData = []byte(strings.Replace(string(profileData), "trusted: true", "trusted: true\n      runtime: docker\n      image: node:24-alpine", 1))
	if err := os.WriteFile(profilePath, profileData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), profileRepository, profilePath, true); err == nil || !strings.Contains(err.Error(), "deployment verification") {
		t.Fatalf("trusted Docker profile registration error = %v", err)
	}

	verificationManifest, err := config.Parse([]byte(`version: 1
project:
  id: trusted-verification
  name: Trusted Verification
  defaultBranch: main
  forge: github
pipeline:
  checks: []
deployments:
  production:
    adapter: command
    run: "true"
    verify:
      - id: revision
        run: "true"
        trusted: true
        proof: revision
policy:
  autonomy: ship
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateManifestSource(verificationManifest, ManifestSourceRepository); err == nil || !strings.Contains(err.Error(), "verify[0].trusted") {
		t.Fatalf("repository trusted verification error = %v", err)
	}
	if err := validateManifestSource(verificationManifest, ManifestSourceLocalProfile); err != nil {
		t.Fatalf("local trusted verification rejected: %v", err)
	}
	verificationManifest.Project.ToolPaths = []string{"/usr/bin"}
	if err := validateManifestSource(verificationManifest, ManifestSourceRepository); err == nil || !strings.Contains(err.Error(), "project.toolPaths") {
		t.Fatalf("repository tool path error = %v", err)
	}
	verificationManifest.Project.ToolPaths = nil
	deployment := verificationManifest.Deployments["production"]
	deployment.Verify[0].Runtime = config.RuntimeDocker
	deployment.Verify[0].Image = "node:24-alpine"
	verificationManifest.Deployments["production"] = deployment
	if err := validateManifestSource(verificationManifest, ManifestSourceLocalProfile); err == nil || !strings.Contains(err.Error(), "host runtime") {
		t.Fatalf("local trusted Docker verification error = %v", err)
	}
}

func TestCanonicalLocalProfileBoundary(t *testing.T) {
	repository := fixtureRepository(t, "true")
	inside := filepath.Join(repository, "operator-profile.yaml")
	data, err := os.ReadFile(filepath.Join(repository, ".releaseplane", "project.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, data, 0o600); err != nil {
		t.Fatal(err)
	}
	service, _ := fixtureService(t)
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, inside, true); err == nil || !strings.Contains(err.Error(), "outside repository") {
		t.Fatalf("inside profile registration error = %v", err)
	}
	symlink := filepath.Join(t.TempDir(), "profile-link.yaml")
	if err := os.Symlink(inside, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, symlink, true); err == nil || !strings.Contains(err.Error(), "outside repository") {
		t.Fatalf("inside symlink profile registration error = %v", err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, t.TempDir(), true); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory profile registration error = %v", err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, filepath.Join(t.TempDir(), "missing.yaml"), true); err == nil || !strings.Contains(err.Error(), "resolve local profile path") {
		t.Fatalf("missing profile registration error = %v", err)
	}
	toolProfile := fixtureExternalProfile(t, "true", false)
	toolProfileData, err := os.ReadFile(toolProfile)
	if err != nil {
		t.Fatal(err)
	}
	toolProfileData = []byte(strings.Replace(string(toolProfileData), "  forge: local", "  forge: local\n  toolPaths:\n    - "+repository, 1))
	if err := os.WriteFile(toolProfile, toolProfileData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, toolProfile, true); err == nil || !strings.Contains(err.Error(), "must be outside the repository") {
		t.Fatalf("repository-controlled tool path error = %v", err)
	}
	nonBinProfile := fixtureExternalProfile(t, "true", false)
	nonBinData, err := os.ReadFile(nonBinProfile)
	if err != nil {
		t.Fatal(err)
	}
	nonBinData = []byte(strings.Replace(string(nonBinData), "  forge: local", "  forge: local\n  toolPaths:\n    - "+t.TempDir(), 1))
	if err := os.WriteFile(nonBinProfile, nonBinData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RegisterProjectWithProfile(context.Background(), repository, nonBinProfile, true); err == nil || !strings.Contains(err.Error(), "dedicated bin directory") {
		t.Fatalf("broad tool path error = %v", err)
	}
}

func TestRegisterProjectCanRevokeApproval(t *testing.T) {
	repository := fixtureRepository(t, "true")
	service, _ := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := service.RegisterProject(context.Background(), repository, false)
	if err != nil {
		t.Fatal(err)
	}
	var metadata ProjectMetadata
	if err := json.Unmarshal(revoked.Payload, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Approved {
		t.Fatalf("approve=false preserved approval: %#v", metadata)
	}
	if _, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"}); err == nil || !strings.Contains(err.Error(), "new or changed") {
		t.Fatalf("CreateRun() after revocation error = %v", err)
	}
}

func TestCreateRunSnapshotsRepositoryAndProjectIdentity(t *testing.T) {
	repository := fixtureRepository(t, "true")
	runCommand(t, repository, "git", "remote", "add", "origin", "https://example.invalid/owner/repository.git")
	service, database := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	var metadata RunMetadata
	if err := json.Unmarshal(created.Payload, &metadata); err != nil {
		t.Fatal(err)
	}
	identity, err := service.Worktrees.Identity(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.RepositoryPath != identity.CanonicalPath || metadata.OriginIdentity != identity.OriginIdentity ||
		metadata.Forge != project.Forge || metadata.ProjectVersion != projectVersion(project) || metadata.ManifestVersion != 1 {
		t.Fatalf("run identity snapshot = %#v, project = %#v, repository = %#v", metadata, project, identity)
	}
	if metadata.OriginIdentity == "https://example.invalid/owner/repository.git" {
		t.Fatal("run payload persisted the origin URL instead of its identity digest")
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
}

func TestDetachedWorktreeUsesExactHeadAndCreatesShipBranch(t *testing.T) {
	repository := fixtureRepository(t, "true")
	runCommand(t, repository, "git", "checkout", "--detach", "-q")
	service, _ := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	wantHead := strings.TrimSpace(runCommandOutput(t, repository, "git", "rev-parse", "HEAD"))
	branch, head, err := service.resolveRunRevision(context.Background(), project, CreateRunInput{Intent: "validate"}, "run_1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if branch != "HEAD" || head != wantHead {
		t.Fatalf("detached Validate target = %q %q, want HEAD %q", branch, head, wantHead)
	}
	branch, head, err = service.resolveRunRevision(context.Background(), project, CreateRunInput{Intent: "ship"}, "run_1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if branch != "releaseplane/candidate-"+wantHead[:12]+"-12345678" || head != wantHead {
		t.Fatalf("detached Ship target = %q %q, want candidate for %q", branch, head, wantHead)
	}
	retryBranch, retryHead, err := service.resolveRunRevision(context.Background(), project, CreateRunInput{Intent: "ship"}, "run_abcdef1234567890")
	if err != nil {
		t.Fatal(err)
	}
	if retryBranch == branch || retryHead != wantHead {
		t.Fatalf("detached Ship retry target = %q %q, first branch %q", retryBranch, retryHead, branch)
	}
}

func TestQueuedRunRejectsChangedOriginIdentity(t *testing.T) {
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
	service.SandboxHostChecks = false
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "validate"})
	if err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "remote", "add", "origin", "https://example.invalid/redirected/repository.git")
	close(releaseBlock)
	if err := <-blockDone; err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusFailed || !strings.Contains(completed.ErrorMessage, "origin identity changed") {
		t.Fatalf("redirected queued run = %+v", completed)
	}
}

func TestSuccessfulRevisionProofRequiresMatchingSuccessfulStep(t *testing.T) {
	steps := []config.Step{
		{ID: "revision", Proof: config.ProofRevision, Required: true},
		{ID: "readiness", Proof: config.ProofReadiness, Required: true},
	}
	if successfulRevisionProof(steps, engine.PipelineResult{Steps: []engine.StepResult{
		{StepID: "verify:revision", Status: engine.StepFailed},
		{StepID: "verify:readiness", Status: engine.StepSucceeded},
	}}) {
		t.Fatal("readiness success was accepted as revision proof")
	}
	if !successfulRevisionProof(steps, engine.PipelineResult{Steps: []engine.StepResult{
		{StepID: "verify:revision", Status: engine.StepSucceeded},
	}}) {
		t.Fatal("successful revision proof was not recognized")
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
	reviewStep, err := database.GetStep(context.Background(), created.ID, "review")
	if err != nil {
		t.Fatal(err)
	}
	var evidence StepEvidence
	if err := json.Unmarshal(reviewStep.Payload, &evidence); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Reports) != 2 || evidence.RepairBranch == "" {
		t.Fatalf("review evidence = %#v", evidence)
	}
	preserved, err := service.Worktrees.ResolveRevision(context.Background(), repository, evidence.RepairBranch)
	if err != nil || preserved != completed.HeadSHA {
		t.Fatalf("preserved repair = %q, %v; want %q", preserved, err, completed.HeadSHA)
	}
}

func TestRepairRejectsProtectedGitHubChanges(t *testing.T) {
	repository := fixtureRepository(t, "true")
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
	repairer := &protectedPathRepairer{}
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
	if completed.Status != store.RunStatusFailed {
		t.Fatalf("run = %+v", completed)
	}
	if !strings.Contains(completed.ErrorMessage, "protected path") || !strings.Contains(completed.ErrorMessage, ".github/workflows/agent.yml") {
		t.Fatalf("unexpected error %q", completed.ErrorMessage)
	}
	if reviewer.calls != 1 || repairer.calls != 1 {
		t.Fatalf("review calls=%d repair calls=%d", reviewer.calls, repairer.calls)
	}
	if _, err := os.Stat(filepath.Join(repository, ".github", "workflows", "agent.yml")); !os.IsNotExist(err) {
		t.Fatalf("protected repair escaped isolated checkout: %v", err)
	}
}

func TestProtectedRepairPaths(t *testing.T) {
	paths := []string{
		"src/app.go",
		".releaseplane/project.yaml",
		".github/workflows/ci.yml",
		"docs/.github-notes.md",
		"package.json",
		"scripts/deploy-production.sh",
		"Dockerfile.production",
		"vitest.config.ts",
	}
	want := ".github/workflows/ci.yml,.releaseplane/project.yaml,Dockerfile.production,package.json,scripts/deploy-production.sh,vitest.config.ts"
	if got := strings.Join(protectedRepairPaths(paths), ","); got != want {
		t.Fatalf("protectedRepairPaths() = %q, want %q", got, want)
	}
}

func TestCriticalAndHighReviewFindingsAlwaysBlockRelease(t *testing.T) {
	for _, severity := range []agent.Severity{agent.SeverityCritical, agent.SeverityHigh} {
		if !isReleaseBlockingFinding(agent.Finding{Severity: severity, Blocking: false}) {
			t.Fatalf("severity %q was allowed to override the release gate", severity)
		}
	}
	if isReleaseBlockingFinding(agent.Finding{Severity: agent.SeverityLow, Blocking: false}) {
		t.Fatal("advisory low-severity finding unexpectedly blocked")
	}
}

func TestRuntimeCommandIsolatesDockerAndCompose(t *testing.T) {
	docker := runtimeCommand(config.Step{ID: "tests", Run: "npm test", Runtime: config.RuntimeDocker, Image: "node:24-alpine"}, "/tmp/project with space", "run_123", map[string]string{"RELEASEPLANE_DEPLOY_SHA": "abc"})
	for _, expected := range []string{"docker run --rm", "--network none", "--pull never", "node:24-alpine", "'/tmp/project with space:/workspace'", "'npm test'"} {
		if !strings.Contains(docker, expected) {
			t.Fatalf("docker command %q missing %q", docker, expected)
		}
	}
	networked := runtimeCommand(config.Step{ID: "tests", Run: "npm test", Runtime: config.RuntimeDocker, Image: "node:24-alpine", Network: true}, "/tmp/project", "run_123", nil)
	if strings.Contains(networked, "--network none") || strings.Contains(networked, "--pull never") {
		t.Fatalf("networked docker command was isolated: %q", networked)
	}
	compose := runtimeCommand(config.Step{ID: "smoke", Run: "npm run smoke", Runtime: config.RuntimeCompose, ComposeService: "api"}, "/tmp/project", "run_123", nil)
	if !strings.Contains(compose, "docker compose") || !strings.Contains(compose, "'api'") {
		t.Fatalf("unexpected compose command %q", compose)
	}
}

func TestHostSandboxPolicyDoesNotExposeGitMetadata(t *testing.T) {
	worktreeDirectory := filepath.Join(t.TempDir(), "checkout")
	policy := hostSandboxPolicy(true, config.Step{Runtime: config.RuntimeHost, Network: true}, worktreeDirectory)
	if !policy.Enabled || !policy.AllowNetwork {
		t.Fatalf("policy = %#v", policy)
	}
	if len(policy.ReadOnlyPaths) != 0 {
		t.Fatalf("host checks can read external Git metadata: %#v", policy.ReadOnlyPaths)
	}
	if got := hostSandboxPolicy(true, config.Step{Runtime: config.RuntimeDocker}, worktreeDirectory); got.Enabled {
		t.Fatalf("docker wrapper unexpectedly received host sandbox: %#v", got)
	}
	if got := hostSandboxPolicy(false, config.Step{Runtime: config.RuntimeHost}, worktreeDirectory); got.Enabled {
		t.Fatalf("disabled fixture sandbox = %#v", got)
	}
	if got := hostSandboxPolicy(true, config.Step{Runtime: config.RuntimeHost, Trusted: true}, worktreeDirectory); got.Enabled {
		t.Fatalf("trusted post-deployment verification was sandboxed: %#v", got)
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
	service.SandboxHostChecks = false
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

func TestSuccessfulCheckThatMutatesSourceCannotProduceEvidence(t *testing.T) {
	repository := fixtureRepository(t, "printf tampered >> .releaseplane/project.yaml")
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
	if completed.Status != store.RunStatusFailed || completed.TestedTreeSHA != "" || completed.ArtifactDigest != "" {
		t.Fatalf("mutating check produced evidence: %+v", completed)
	}
}

func TestDeploymentWritesStartedAndTerminalReceipts(t *testing.T) {
	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  production:
    adapter: command
    run: test -n "$RELEASEPLANE_DEPLOYMENT_ID"
    approval: never
    verify:
      - id: revision
        run: test -n "$RELEASEPLANE_DEPLOY_SHA"
        proof: revision
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	receipts, err := database.ListDeploymentReceipts(context.Background(), completed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 2 || receipts[0].Status != store.DeploymentStatusStarted || receipts[1].Status != store.DeploymentStatusSucceeded || !receipts[1].Verified {
		t.Fatalf("receipts = %+v", receipts)
	}
}

func TestShipSelectsSoleNonProductionEnvironment(t *testing.T) {
	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  staging:
    adapter: command
    run: "true"
    approval: never
    verify:
      - id: revision
        run: test -n "$RELEASEPLANE_DEPLOY_SHA"
        proof: revision
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	var projectMetadata ProjectMetadata
	if err := json.Unmarshal(project.Payload, &projectMetadata); err != nil {
		t.Fatal(err)
	}
	if strings.Join(projectMetadata.Environments, ",") != "staging" {
		t.Fatalf("project environments = %#v", projectMetadata.Environments)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	var metadata RunMetadata
	if err := json.Unmarshal(completed.Payload, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Environment != "staging" {
		t.Fatalf("selected environment = %q", metadata.Environment)
	}
}

func TestShipRequiresSelectionForMultipleNonProductionEnvironments(t *testing.T) {
	repository := fixtureRepository(t, "true")
	configureGitHubShipDeployment(t, repository, `
deployments:
  preview:
    adapter: command
    run: "true"
    verify:
      - {id: revision, run: 'test -n "$RELEASEPLANE_DEPLOY_SHA"', proof: revision}
  staging:
    adapter: command
    run: "true"
    verify:
      - {id: revision, run: 'test -n "$RELEASEPLANE_DEPLOY_SHA"', proof: revision}
`)
	service, _ := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err == nil || !strings.Contains(err.Error(), "configured targets: preview, staging") {
		t.Fatalf("CreateRun() error = %v", err)
	}
}

func TestLocalForgeShipStopsBeforeDeployment(t *testing.T) {
	repository := fixtureRepository(t, "true")
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), "autonomy: validate", "autonomy: ship", 1) + `
deployments:
  production:
    adapter: command
    run: "true"
    approval: never
    verify:
      - {id: revision, run: 'test -n "$RELEASEPLANE_DEPLOY_SHA"', proof: revision}
`
	if err := os.WriteFile(manifestPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "--amend", "--no-edit", "-q")

	service, database := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusFailed || !strings.Contains(completed.ErrorMessage, `ship requires project.forge "github"`) {
		t.Fatalf("local Ship run = %+v", completed)
	}
	receipts, err := database.ListDeploymentReceipts(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 0 {
		t.Fatalf("local Ship created deployment receipts: %+v", receipts)
	}
}

func TestGitHubShipPublishesEvidenceBeforeInformedApproval(t *testing.T) {
	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  production:
    adapter: command
    run: "true"
    approval: always
    verify:
      - {id: revision, run: 'test -n "$RELEASEPLANE_DEPLOY_SHA"', proof: revision}
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}

	var approval store.Approval
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		approvals, listErr := database.ListApprovals(context.Background(), created.ID)
		if listErr != nil {
			t.Fatal(listErr)
		}
		if len(approvals) == 1 {
			approval = approvals[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if approval.ID == "" {
		t.Fatal("timed out waiting for approval")
	}
	pending, err := database.GetRun(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	var evidence map[string]string
	if err := json.Unmarshal(approval.Payload, &evidence); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"base": pending.BaseSHA, "head": pending.HeadSHA, "testedTree": pending.TestedTreeSHA,
		"pullRequestUrl": github.pullRequestURL,
	}
	for key, value := range want {
		if evidence[key] != value || value == "" {
			t.Errorf("approval evidence[%q] = %q, want %q", key, evidence[key], value)
		}
	}
	github.mu.Lock()
	createdBeforeApproval := github.created
	statusBeforeApproval := github.statusPublished
	mergedBeforeApproval := github.merged
	github.mu.Unlock()
	if !createdBeforeApproval || !statusBeforeApproval || mergedBeforeApproval {
		t.Fatalf("GitHub state before approval: created=%t status=%t merged=%t", createdBeforeApproval, statusBeforeApproval, mergedBeforeApproval)
	}
	if _, err := service.ResolveApproval(context.Background(), approval.ID, true, "test", "evidence reviewed"); err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded || completed.MergeSHA == "" {
		t.Fatalf("approved GitHub Ship run = %+v", completed)
	}
}

func TestHTTPSWebhookShipSendsProvenanceAndIdempotency(t *testing.T) {
	type capturedRequest struct {
		Method             string
		ContentType        string
		IdempotencyKey     string
		DeploymentIDHeader string
		Payload            map[string]string
	}
	received := make(chan capturedRequest, 1)
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		payload := make(map[string]string)
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		received <- capturedRequest{
			Method:             request.Method,
			ContentType:        request.Header.Get("Content-Type"),
			IdempotencyKey:     request.Header.Get("Idempotency-Key"),
			DeploymentIDHeader: request.Header.Get("X-ReleasePlane-Deployment-ID"),
			Payload:            payload,
		}
		return httpResponse(request, http.StatusAccepted, nil), nil
	})

	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  production:
    adapter: webhook
    url: https://deploy.example.test/hooks/release
    approval: never
    verify:
      - id: revision
        run: test -n "$RELEASEPLANE_DEPLOY_SHA"
        proof: revision
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	service.HTTPClient.Transport = transport
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}

	var captured capturedRequest
	select {
	case captured = <-received:
	case <-time.After(time.Second):
		t.Fatal("webhook request was not received")
	}
	if captured.Method != http.MethodPost || captured.ContentType != "application/json" {
		t.Fatalf("request method/content-type = %q/%q", captured.Method, captured.ContentType)
	}
	deploymentID := captured.Payload["deploymentId"]
	if deploymentID == "" || captured.IdempotencyKey != deploymentID || captured.DeploymentIDHeader != deploymentID || captured.Payload["idempotencyKey"] != deploymentID {
		t.Fatalf("inconsistent deployment identity: request=%+v", captured)
	}
	wantPayload := map[string]string{
		"runId":          created.ID,
		"environment":    "production",
		"deploymentId":   deploymentID,
		"idempotencyKey": deploymentID,
		"sha":            completed.MergeSHA,
		"testedTree":     completed.TestedTreeSHA,
	}
	if len(captured.Payload) != len(wantPayload) {
		t.Fatalf("payload = %#v, want %#v", captured.Payload, wantPayload)
	}
	for key, want := range wantPayload {
		if got := captured.Payload[key]; got != want {
			t.Errorf("payload[%q] = %q, want %q", key, got, want)
		}
	}
}

func TestHTTPSWebhookShipDoesNotFollowRedirects(t *testing.T) {
	var redirectedRequests atomic.Int32
	var destinationRequests atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "destination.example.test" {
			destinationRequests.Add(1)
			return httpResponse(request, http.StatusNoContent, nil), nil
		}
		redirectedRequests.Add(1)
		header := make(http.Header)
		header.Set("Location", "https://destination.example.test/deploy")
		return httpResponse(request, http.StatusTemporaryRedirect, header), nil
	})

	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  production:
    adapter: webhook
    url: https://deploy.example.test/redirect
    approval: never
    verify:
      - id: revision
        run: test -n "$RELEASEPLANE_DEPLOY_SHA"
        proof: revision
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	service.HTTPClient.Transport = transport
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusFailed || !strings.Contains(completed.ErrorMessage, "webhook returned HTTP 307") {
		t.Fatalf("run = %+v", completed)
	}
	if got := redirectedRequests.Load(); got != 1 {
		t.Fatalf("redirect endpoint requests = %d, want 1", got)
	}
	if got := destinationRequests.Load(); got != 0 {
		t.Fatalf("redirect destination was called %d time(s)", got)
	}
}

func TestDigitalOceanAppDeploymentCommand(t *testing.T) {
	const appID = "12345678-1234-1234-1234-123456789abc"
	tests := []struct {
		name         string
		forceRebuild bool
		want         string
	}{
		{name: "standard", want: "doctl apps create-deployment '" + appID + "' --wait --output json"},
		{name: "force rebuild", forceRebuild: true, want: "doctl apps create-deployment '" + appID + "' --wait --output json --force-rebuild"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := digitalOceanAppDeploymentCommand(appID, test.forceRebuild); got != test.want {
				t.Fatalf("digitalOceanAppDeploymentCommand() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDeploymentCommandUsesConfiguredTimeout(t *testing.T) {
	repository := fixtureRepository(t, "true")
	service, database := fixtureService(t)
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	run, err := database.CreateRun(context.Background(), store.Run{
		ID: "timeout-run", ProjectID: project.ID, Status: store.RunStatusQueued,
	}, store.Step{
		RunID: "timeout-run", ID: "deploy:production", Name: "Deploy production",
		Status: store.StepStatusQueued, Required: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	capture := &capturingExecutor{}
	service.Executor = capture
	_, err = service.runDeployment(context.Background(), run, worktree.Checkout{Path: repository}, "production", config.Deployment{
		Adapter: config.DeploymentAdapterCommand, Run: "true", TimeoutSeconds: 4321,
	}, []string{"/opt/project/bin"}, "deployment-id", "deployment-sha", "tested-tree", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	steps := capture.Steps()
	if len(steps) != 1 || steps[0].Timeout != 4321*time.Second || strings.Join(steps[0].ToolPaths, ",") != "/opt/project/bin" {
		t.Fatalf("deployment steps = %#v", steps)
	}
}

func TestLegacyRunSnapshotDefaultsDeploymentTimeout(t *testing.T) {
	manifest, err := config.Parse([]byte(`version: 1
project:
  id: legacy-project
  name: Legacy Project
  defaultBranch: main
  forge: github
pipeline:
  checks: []
deployments:
  production:
    adapter: command
    run: "true"
    verify:
      - id: revision
        run: "true"
        proof: revision
policy:
  autonomy: ship
`))
	if err != nil {
		t.Fatal(err)
	}
	deployment := manifest.Deployments["production"]
	deployment.TimeoutSeconds = 0
	manifest.Deployments["production"] = deployment
	metadata := RunMetadata{
		HeadSHA: "head", RepositoryPath: "/tmp/repository", OriginIdentity: "origin",
		Forge: "github", ProjectVersion: "version", ManifestVersion: 1,
		ManifestDigest: "digest", Manifest: manifest,
	}
	if err := validateRunMetadata(metadata); err != nil {
		t.Fatal(err)
	}
	if got := manifest.Deployments["production"].TimeoutSeconds; got != 1800 {
		t.Fatalf("legacy deployment timeout = %d, want 1800", got)
	}
}

func TestAutonomyPreventsUnauthorizedShipping(t *testing.T) {
	for _, autonomy := range []config.Autonomy{config.AutonomyObserve, config.AutonomyValidate, config.AutonomyPrepare} {
		if err := authorizeIntent(autonomy, "ship"); err == nil {
			t.Fatalf("autonomy %s allowed ship", autonomy)
		}
	}
	for _, autonomy := range []config.Autonomy{config.AutonomyShip, config.AutonomyAutopilot} {
		if err := authorizeIntent(autonomy, "ship"); err != nil {
			t.Fatalf("autonomy %s rejected ship: %v", autonomy, err)
		}
	}
}

func TestDeploymentSecretIsExplicitAndRedactedFromEvidence(t *testing.T) {
	t.Setenv("RELEASEPLANE_TEST_PIPELINE_SECRET", "top-secret-value")
	repository := fixtureRepository(t, "true")
	github := configureGitHubShipDeployment(t, repository, `
deployments:
  production:
    adapter: command
    run: printf '%s' "$TEST_SECRET"
    approval: never
    secrets:
      TEST_SECRET: env://RELEASEPLANE_TEST_PIPELINE_SECRET
    verify:
      - id: revision
        run: test -n "$RELEASEPLANE_DEPLOY_SHA"
        proof: revision
`)
	service, database := fixtureService(t)
	service.GitHub.Runner = github
	project, err := service.RegisterProject(context.Background(), repository, true)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateRun(context.Background(), CreateRunInput{ProjectID: project.ID, Intent: "ship"})
	if err != nil {
		t.Fatal(err)
	}
	completed := waitForRun(t, database, created.ID)
	if completed.Status != store.RunStatusSucceeded {
		t.Fatalf("run = %+v", completed)
	}
	steps, err := database.ListSteps(context.Background(), completed.ID)
	if err != nil {
		t.Fatal(err)
	}
	var deploymentStep *store.Step
	for index := range steps {
		if steps[index].ID == "deploy:production" {
			deploymentStep = &steps[index]
			break
		}
	}
	if deploymentStep == nil || strings.Contains(string(deploymentStep.Payload), "top-secret-value") || !strings.Contains(string(deploymentStep.Payload), "[REDACTED]") {
		t.Fatalf("secret leaked or redaction missing: %+v", deploymentStep)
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

type protectedPathRepairer struct{ calls int }

func (r *protectedPathRepairer) Repair(_ context.Context, request agent.RepairRequest) error {
	r.calls++
	directory := filepath.Join(request.Repository, ".github", "workflows")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "agent.yml"), []byte("name: agent-controlled\n"), 0o600)
}

type cancellationExecutor struct {
	once     sync.Once
	started  chan struct{}
	finished chan struct{}
}

type capturingExecutor struct {
	mu    sync.Mutex
	steps []engine.Step
}

func (e *capturingExecutor) Run(_ context.Context, step engine.Step, _ io.Writer) engine.StepResult {
	e.mu.Lock()
	e.steps = append(e.steps, step)
	e.mu.Unlock()
	return engine.StepResult{
		StepID: step.ID, Status: engine.StepSucceeded, ExitCode: 0,
		StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
	}
}

func (e *capturingExecutor) Steps() []engine.Step {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.Step(nil), e.steps...)
}

func (e *cancellationExecutor) Run(ctx context.Context, step engine.Step, _ io.Writer) engine.StepResult {
	e.once.Do(func() { close(e.started) })
	<-ctx.Done()
	close(e.finished)
	return engine.StepResult{
		StepID: step.ID, Status: engine.StepCancelled, ExitCode: -1,
		Error: ctx.Err().Error(), FinishedAt: time.Now().UTC(),
	}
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
	service.SandboxHostChecks = false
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

func fixtureRepositoryWithoutManifest(t *testing.T) string {
	t.Helper()
	repository := fixtureRepository(t, "true")
	runCommand(t, repository, "git", "rm", "-qr", ".releaseplane")
	runCommand(t, repository, "git", "commit", "-qm", "remove repository manifest")
	return repository
}

func fixtureExternalProfile(t *testing.T, checkCommand string, trusted bool) string {
	t.Helper()
	directory := t.TempDir()
	path := filepath.Join(directory, "project.yaml")
	trustedLine := ""
	if trusted {
		trustedLine = "\n      trusted: true"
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
      run: ` + checkCommand + trustedLine + `
      timeoutSeconds: 10
policy:
  autonomy: validate
  resourceWeight: 1
  requireCleanTree: true
`
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func configureGitHubShipDeployment(t *testing.T, repository, deploymentYAML string) *githubFixtureRunner {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "origin.git")
	runCommand(t, repository, "git", "clone", "--bare", ".", remote)
	runCommand(t, repository, "git", "remote", "add", "origin", remote)
	runCommand(t, repository, "git", "checkout", "-qb", "feature/releaseplane")
	manifestPath := filepath.Join(repository, ".releaseplane", "project.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), "forge: local", "forge: github", 1)
	updated = strings.Replace(updated, "autonomy: validate", "autonomy: ship", 1) + deploymentYAML
	if err := os.WriteFile(manifestPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, repository, "git", "add", ".releaseplane/project.yaml")
	runCommand(t, repository, "git", "commit", "-qm", "configure GitHub ship fixture")
	return &githubFixtureRunner{branch: "feature/releaseplane", pullRequestURL: "https://github.test/fixture/repository/pull/7"}
}

type githubFixtureRunner struct {
	mu              sync.Mutex
	branch          string
	pullRequestURL  string
	created         bool
	merged          bool
	statusPublished bool
	baseSHA         string
	headSHA         string
	mergeSHA        string
}

func (r *githubFixtureRunner) Run(ctx context.Context, directory, executable string, arguments ...string) ([]byte, error) {
	if executable == "git" {
		return runFixtureCommand(ctx, directory, executable, arguments...)
	}
	if executable != "gh" {
		return nil, fmt.Errorf("unexpected fixture executable %q", executable)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(arguments) < 2 {
		return nil, fmt.Errorf("unexpected gh arguments %q", arguments)
	}
	switch arguments[0] {
	case "auth":
		if arguments[1] == "status" {
			return []byte("authenticated"), nil
		}
	case "repo":
		if arguments[1] == "view" {
			return []byte(`{"nameWithOwner":"fixture/repository"}`), nil
		}
	case "api":
		r.statusPublished = true
		return []byte(`{}`), nil
	case "pr":
		switch arguments[1] {
		case "create":
			r.created = true
			var err error
			r.headSHA, err = fixtureRevision(ctx, directory, r.branch)
			if err != nil {
				return nil, err
			}
			r.baseSHA, err = fixtureRevision(ctx, directory, "refs/remotes/origin/main")
			if err != nil {
				return nil, err
			}
			return []byte(r.pullRequestURL), nil
		case "edit":
			if !r.created {
				return nil, fmt.Errorf("pull request does not exist")
			}
			return nil, nil
		case "view":
			if !r.created {
				return nil, fmt.Errorf("pull request does not exist")
			}
			state := "OPEN"
			if r.merged {
				state = "MERGED"
			}
			pullRequest := map[string]any{
				"number": 7, "url": r.pullRequestURL, "state": state,
				"headRefOid": r.headSHA, "baseRefName": "main", "baseRefOid": r.baseSHA,
				"mergeCommit": map[string]string{"oid": r.mergeSHA},
			}
			return json.Marshal(pullRequest)
		case "merge":
			for _, argument := range arguments {
				if argument == "--admin" {
					return nil, fmt.Errorf("fixture refused administrator bypass")
				}
			}
			if !containsArgumentPair(arguments, "--match-head-commit", r.headSHA) {
				return nil, fmt.Errorf("native merge did not pin head %s: %q", r.headSHA, arguments)
			}
			tree, err := runFixtureCommand(ctx, directory, "git", "merge-tree", "--write-tree", r.baseSHA, r.headSHA)
			if err != nil {
				return nil, err
			}
			commit := exec.CommandContext(ctx, "git", "commit-tree", strings.TrimSpace(string(tree)), "-p", r.baseSHA, "-p", r.headSHA, "-m", "GitHub fixture merge")
			commit.Dir = directory
			commit.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=GitHub Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
				"GIT_COMMITTER_NAME=GitHub Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
			output, err := commit.CombinedOutput()
			if err != nil {
				return nil, fmt.Errorf("create fixture merge commit: %w: %s", err, strings.TrimSpace(string(output)))
			}
			r.mergeSHA = strings.TrimSpace(string(output))
			if _, err := runFixtureCommand(ctx, directory, "git", "push", "origin", r.mergeSHA+":refs/heads/main"); err != nil {
				return nil, err
			}
			r.merged = true
			return nil, nil
		}
	}
	return nil, fmt.Errorf("unexpected gh arguments %q", arguments)
}

func fixtureRevision(ctx context.Context, directory, revision string) (string, error) {
	output, err := runFixtureCommand(ctx, directory, "git", "rev-parse", revision+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func runFixtureCommand(ctx context.Context, directory, executable string, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, executable, arguments...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s %s: %w: %s", executable, strings.Join(arguments, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func containsArgumentPair(arguments []string, key, value string) bool {
	for index := 0; index+1 < len(arguments); index++ {
		if arguments[index] == key && arguments[index+1] == value {
			return true
		}
	}
	return false
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func httpResponse(request *http.Request, status int, header http.Header) *http.Response {
	if header == nil {
		header = make(http.Header)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    request,
	}
}

func runCommand(t *testing.T, directory, command string, arguments ...string) {
	t.Helper()
	cmd := exec.Command(command, arguments...)
	cmd.Dir = directory
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s", command, err, output)
	}
}

func runCommandOutput(t *testing.T, directory, command string, arguments ...string) string {
	t.Helper()
	cmd := exec.Command(command, arguments...)
	cmd.Dir = directory
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", command, err, output)
	}
	return string(output)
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
