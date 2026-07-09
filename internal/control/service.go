package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/releaseplane/releaseplane/internal/agent"
	"github.com/releaseplane/releaseplane/internal/config"
	"github.com/releaseplane/releaseplane/internal/engine"
	"github.com/releaseplane/releaseplane/internal/forge"
	"github.com/releaseplane/releaseplane/internal/store"
	"github.com/releaseplane/releaseplane/internal/worktree"
)

type Service struct {
	Store         *store.Store
	Scheduler     *engine.Scheduler
	Worktrees     worktree.Manager
	Reviewer      agent.Reviewer
	Repairer      agent.Repairer
	Executor      engine.Executor
	ArtifactsRoot string
	HTTPClient    *http.Client
	GitHub        forge.GitHub

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
}

type CreateRunInput struct {
	ProjectID     string `json:"projectId"`
	Intent        string `json:"intent"`
	Branch        string `json:"branch,omitempty"`
	Environment   string `json:"environment,omitempty"`
	RequestedBy   string `json:"requestedBy,omitempty"`
	ForceApproval bool   `json:"forceApproval,omitempty"`
}

type RunMetadata struct {
	Intent         string           `json:"intent"`
	Branch         string           `json:"branch"`
	Environment    string           `json:"environment"`
	RequestedBy    string           `json:"requestedBy,omitempty"`
	ForceApproval  bool             `json:"forceApproval,omitempty"`
	HeadSHA        string           `json:"headSha"`
	ManifestDigest string           `json:"manifestDigest"`
	Manifest       *config.Manifest `json:"manifest"`
}

type ProjectMetadata struct {
	Approved       bool   `json:"approved"`
	ManifestDigest string `json:"manifestDigest"`
}

type StepEvidence struct {
	ExitCode int                 `json:"exitCode,omitempty"`
	Output   string              `json:"output,omitempty"`
	Report   *agent.ReviewReport `json:"report,omitempty"`
}

func NewService(database *store.Store, scheduler *engine.Scheduler, worktrees worktree.Manager, artifactsRoot string) *Service {
	return &Service{
		Store:         database,
		Scheduler:     scheduler,
		Worktrees:     worktrees,
		Reviewer:      agent.CodexReviewer{},
		Repairer:      agent.CodexRepairer{},
		Executor:      engine.ShellExecutor{},
		ArtifactsRoot: artifactsRoot,
		HTTPClient:    &http.Client{Timeout: 30 * time.Second},
		GitHub:        forge.GitHub{},
		cancels:       make(map[string]context.CancelFunc),
	}
}

func (s *Service) RegisterProject(ctx context.Context, root string, approve bool) (store.Project, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return store.Project{}, fmt.Errorf("resolve project path: %w", err)
	}
	manifest, digest, err := loadManifest(absolute)
	if err != nil {
		return store.Project{}, err
	}
	metadata := ProjectMetadata{Approved: approve, ManifestDigest: digest}
	payload, _ := json.Marshal(metadata)
	project := store.Project{
		ID:             manifest.Project.ID,
		Name:           manifest.Project.Name,
		RepositoryPath: absolute,
		ManifestPath:   config.ManifestPath(absolute),
		DefaultBranch:  manifest.Project.DefaultBranch,
		Forge:          string(manifest.Project.Forge),
		Payload:        payload,
	}
	if existing, lookupErr := s.Store.GetProject(ctx, project.ID); lookupErr == nil {
		var existingMetadata ProjectMetadata
		_ = json.Unmarshal(existing.Payload, &existingMetadata)
		if existingMetadata.ManifestDigest == digest && existingMetadata.Approved {
			metadata.Approved = true
			project.Payload, _ = json.Marshal(metadata)
		}
		return s.Store.UpdateProject(ctx, project)
	} else if !errors.Is(lookupErr, store.ErrNotFound) {
		return store.Project{}, lookupErr
	}
	return s.Store.CreateProject(ctx, project)
}

func (s *Service) CreateRun(ctx context.Context, input CreateRunInput) (store.Run, error) {
	if input.Intent != "review" && input.Intent != "validate" && input.Intent != "ship" {
		return store.Run{}, fmt.Errorf("intent must be review, validate, or ship")
	}
	project, err := s.Store.GetProject(ctx, input.ProjectID)
	if err != nil {
		return store.Run{}, err
	}
	branch := input.Branch
	if branch == "" {
		branch, _ = s.Worktrees.CurrentBranch(ctx, project.RepositoryPath)
	}
	if branch == "" {
		branch = project.DefaultBranch
	}
	headSHA, err := s.Worktrees.ResolveRevision(ctx, project.RepositoryPath, branch)
	if err != nil {
		return store.Run{}, err
	}
	manifestData, err := s.Worktrees.ReadFileAtRevision(ctx, project.RepositoryPath, headSHA, config.ProjectManifestRelativePath)
	if err != nil {
		return store.Run{}, err
	}
	manifest, digest, err := parseManifest(manifestData)
	if err != nil {
		return store.Run{}, err
	}
	var projectMetadata ProjectMetadata
	if err := json.Unmarshal(project.Payload, &projectMetadata); err != nil {
		return store.Run{}, fmt.Errorf("decode project approval: %w", err)
	}
	if !projectMetadata.Approved || projectMetadata.ManifestDigest != digest {
		return store.Run{}, fmt.Errorf("project manifest at %s is new or changed; add the project again to approve digest %s", headSHA, digest)
	}
	environment := input.Environment
	if input.Intent == "ship" {
		if environment == "" {
			if _, exists := manifest.Deployments["production"]; exists {
				environment = "production"
			}
		}
		if environment == "" {
			return store.Run{}, fmt.Errorf("ship requires an environment and this project has no production deployment")
		}
		if _, exists := manifest.Deployments[environment]; !exists {
			return store.Run{}, fmt.Errorf("deployment environment %q is not configured", environment)
		}
	}
	metadata := RunMetadata{Intent: input.Intent, Branch: branch, Environment: environment, RequestedBy: input.RequestedBy, ForceApproval: input.ForceApproval, HeadSHA: headSHA, ManifestDigest: digest, Manifest: manifest}
	payload, _ := json.Marshal(metadata)
	runID, err := newID("run")
	if err != nil {
		return store.Run{}, err
	}
	steps := buildStoreSteps(runID, input.Intent, environment, manifest)
	run, err := s.Store.CreateRun(ctx, store.Run{
		ID:        runID,
		ProjectID: project.ID,
		Status:    store.RunStatusQueued,
		Trigger:   "local-api",
		HeadSHA:   headSHA,
		Payload:   payload,
	}, steps...)
	if err != nil {
		return store.Run{}, err
	}
	_ = s.appendEvent(ctx, project.ID, run.ID, "run.queued", metadata)
	s.start(run.ID)
	return run, nil
}

func (s *Service) CancelRun(ctx context.Context, runID string) error {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status.IsTerminal() {
		return fmt.Errorf("run %s is already %s", runID, run.Status)
	}
	status := store.RunStatusCancelling
	if _, err := s.Store.UpdateRun(ctx, runID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	s.mu.Lock()
	cancel := s.cancels[runID]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *Service) ResolveApproval(ctx context.Context, approvalID string, approved bool, actor, comment string) (store.Approval, error) {
	status := store.ApprovalStatusRejected
	if approved {
		status = store.ApprovalStatusApproved
	}
	return s.Store.ResolveApproval(ctx, approvalID, store.ApprovalResolution{Status: status, ResolvedBy: actor, Comment: comment})
}

func (s *Service) start(runID string) {
	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancels[runID] = cancel
	s.mu.Unlock()
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.failRun(context.Background(), runID, fmt.Errorf("release worker panicked: %v", recovered))
			}
			s.mu.Lock()
			delete(s.cancels, runID)
			s.mu.Unlock()
			cancel()
		}()
		s.execute(runCtx, runID)
	}()
}

func (s *Service) execute(ctx context.Context, runID string) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	project, err := s.Store.GetProject(ctx, run.ProjectID)
	if err != nil {
		s.failRun(ctx, runID, err)
		return
	}
	var metadata RunMetadata
	if err := json.Unmarshal(run.Payload, &metadata); err != nil {
		s.failRun(ctx, runID, err)
		return
	}
	if metadata.Manifest == nil || metadata.ManifestDigest == "" || metadata.HeadSHA == "" {
		s.failRun(ctx, runID, errors.New("run is missing its immutable manifest snapshot"))
		return
	}
	manifest := metadata.Manifest

	err = s.Scheduler.Execute(ctx, engine.Job{
		ProjectID:   project.ID,
		Environment: metadata.Environment,
		Weight:      manifest.Policy.ResourceWeight,
		Run: func(jobCtx context.Context) error {
			return s.executeLocked(jobCtx, run, project, manifest, metadata)
		},
	})
	if err != nil {
		s.failRun(ctx, runID, err)
	}
}

func (s *Service) executeLocked(ctx context.Context, run store.Run, project store.Project, manifest *config.Manifest, metadata RunMetadata) error {
	status := store.RunStatusPreparing
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	if manifest.Policy.RequireCleanTree {
		clean, err := s.Worktrees.IsClean(ctx, project.RepositoryPath)
		if err != nil {
			return err
		}
		if !clean {
			return fmt.Errorf("repository has uncommitted changes and policy.requireCleanTree is true")
		}
	}
	baseSHA, err := s.Worktrees.ResolveRevision(ctx, project.RepositoryPath, project.DefaultBranch)
	if manifest.Project.Forge == config.ForgeGitHub {
		baseSHA, err = s.GitHub.FetchBase(ctx, project.RepositoryPath, project.DefaultBranch)
	}
	if err != nil {
		return err
	}
	reviewCheckout, err := s.Worktrees.Prepare(ctx, project.RepositoryPath, run.ID+"_review", metadata.HeadSHA)
	if err != nil {
		return err
	}
	defer s.Worktrees.Remove(context.Background(), reviewCheckout)
	_, checkoutDigest, err := loadManifest(reviewCheckout.Path)
	if err != nil {
		return err
	}
	if checkoutDigest != metadata.ManifestDigest {
		return fmt.Errorf("checked-out manifest digest %s does not match approved run digest %s", checkoutDigest, metadata.ManifestDigest)
	}
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{BaseSHA: &baseSHA, HeadSHA: &reviewCheckout.Revision}); err != nil {
		return err
	}

	logWriter, closeLog := s.openLog(run.ID)
	defer closeLog()

	if manifest.Pipeline.Review != nil && manifest.Pipeline.Review.Provider == config.ReviewProviderCodex {
		reviewBase := project.DefaultBranch
		if manifest.Project.Forge == config.ForgeGitHub {
			reviewBase = "origin/" + project.DefaultBranch
		}
		reviewCheckout, err = s.executeReview(ctx, run, reviewBase, reviewCheckout, manifest.Pipeline.Review.MaxRepairIterations)
		if err != nil {
			return err
		}
	}
	if metadata.Intent == "review" {
		return s.succeedRun(ctx, run.ID, "run.review_succeeded")
	}
	candidate, err := s.Worktrees.SyntheticMerge(ctx, project.RepositoryPath, baseSHA, reviewCheckout.Revision)
	if err != nil {
		return err
	}
	checkout, err := s.Worktrees.Prepare(ctx, project.RepositoryPath, run.ID, candidate.Commit)
	if err != nil {
		return err
	}
	defer s.Worktrees.Remove(context.Background(), checkout)

	status = store.RunStatusTesting
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	checkResult := s.runSteps(ctx, run, checkout.Path, "check", manifest.Pipeline.Checks, nil, logWriter)
	if checkResult.Status != engine.PipelineSucceeded {
		return fmt.Errorf("required validation checks did not pass")
	}
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{TestedTreeSHA: &candidate.Tree}); err != nil {
		return err
	}
	if metadata.Intent == "validate" {
		return s.succeedRun(ctx, run.ID, "run.validation_succeeded")
	}

	mergeSHA := ""
	deployedSHA := candidate.Commit
	if manifest.Project.Forge == config.ForgeGitHub {
		status = store.RunStatusMerging
		if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
			return err
		}
		if err := s.GitHub.EnsureReady(ctx, project.RepositoryPath); err != nil {
			return err
		}
		if reviewCheckout.Revision == baseSHA {
			mergeSHA = reviewCheckout.Revision
		} else {
			if metadata.Branch == project.DefaultBranch {
				return fmt.Errorf("GitHub shipping requires a feature branch when local %s differs from origin/%s", project.DefaultBranch, project.DefaultBranch)
			}
			if err := s.GitHub.PushRevision(ctx, project.RepositoryPath, reviewCheckout.Revision, metadata.Branch); err != nil {
				return err
			}
			pullRequest, err := s.GitHub.EnsurePullRequest(ctx, project.RepositoryPath, project.DefaultBranch, metadata.Branch,
				s.GitHub.CommitTitle(ctx, project.RepositoryPath, reviewCheckout.Revision),
				"Validated locally by ReleasePlane.\n\nTested tree: `"+candidate.Tree+"`")
			if err != nil {
				return err
			}
			if pullRequest.HeadRefOID != "" && pullRequest.HeadRefOID != reviewCheckout.Revision {
				return fmt.Errorf("pull request head %s does not match reviewed head %s", pullRequest.HeadRefOID, reviewCheckout.Revision)
			}
			latestBase, err := s.GitHub.FetchBase(ctx, project.RepositoryPath, project.DefaultBranch)
			if err != nil {
				return err
			}
			if latestBase != baseSHA {
				return fmt.Errorf("base branch moved from %s to %s after validation; run again", baseSHA, latestBase)
			}
			if err := s.GitHub.PublishStatus(ctx, project.RepositoryPath, reviewCheckout.Revision, "success", "Validated merge tree "+candidate.Tree[:12], pullRequest.URL); err != nil {
				return err
			}
			mergeSHA, err = s.GitHub.MergeExact(ctx, project.RepositoryPath, pullRequest.Number, project.DefaultBranch, baseSHA, reviewCheckout.Revision, candidate.Commit)
			if err != nil {
				return err
			}
			if err := s.GitHub.FetchAndVerifyTree(ctx, project.RepositoryPath, project.DefaultBranch, mergeSHA, candidate.Tree); err != nil {
				return err
			}
		}
		deployedSHA = mergeSHA
		if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{MergeSHA: &mergeSHA}); err != nil {
			return err
		}
	}

	deployment := manifest.Deployments[metadata.Environment]
	if metadata.ForceApproval || requiresApproval(deployment, manifest.Policy) {
		if err := s.awaitApproval(ctx, run, metadata.Environment); err != nil {
			return err
		}
	}
	status = store.RunStatusDeploying
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	if err := s.runDeployment(ctx, run, checkout, metadata.Environment, deployment, deployedSHA, candidate.Tree, logWriter); err != nil {
		return err
	}
	status = store.RunStatusVerifying
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	verifyEnvironment := map[string]string{
		"RELEASEPLANE_RUN_ID":      run.ID,
		"RELEASEPLANE_ENVIRONMENT": metadata.Environment,
		"RELEASEPLANE_DEPLOY_SHA":  deployedSHA,
		"RELEASEPLANE_TESTED_TREE": candidate.Tree,
	}
	verifyResult := s.runSteps(ctx, run, checkout.Path, "verify", deployment.Verify, verifyEnvironment, logWriter)
	verified := verifyResult.Status == engine.PipelineSucceeded
	receiptID, _ := newID("deployment")
	receiptStatus := store.DeploymentStatusSucceeded
	if !verified {
		receiptStatus = store.DeploymentStatusFailed
	}
	_, receiptErr := s.Store.CreateDeploymentReceipt(ctx, store.DeploymentReceipt{
		ID:            receiptID,
		RunID:         run.ID,
		Environment:   metadata.Environment,
		Adapter:       string(deployment.Adapter),
		Status:        receiptStatus,
		BaseSHA:       baseSHA,
		HeadSHA:       reviewCheckout.Revision,
		TestedTreeSHA: candidate.Tree,
		MergeSHA:      mergeSHA,
		DeployedSHA:   deployedSHA,
		Verified:      verified,
		Payload:       json.RawMessage(`{"source":"local-control-plane"}`),
	})
	if receiptErr != nil {
		return receiptErr
	}
	if !verified {
		return fmt.Errorf("deployment completed but production verification failed")
	}
	return s.succeedRun(ctx, run.ID, "run.ship_succeeded")
}

func (s *Service) executeReview(ctx context.Context, run store.Run, baseBranch string, checkout worktree.Checkout, maxRepairIterations int) (worktree.Checkout, error) {
	running := store.StepStatusRunning
	if _, err := s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Status: &running}); err != nil {
		return checkout, err
	}
	for attempt := 0; ; attempt++ {
		status := store.RunStatusReviewing
		if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status, HeadSHA: &checkout.Revision}); err != nil {
			return checkout, err
		}
		report, err := s.Reviewer.Review(ctx, agent.ReviewRequest{Repository: checkout.Path, BaseBranch: baseBranch})
		if err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			_, _ = s.Store.UpdateStep(context.Background(), run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message})
			return checkout, err
		}
		evidence, _ := json.Marshal(StepEvidence{Report: &report})
		blocking := make([]agent.Finding, 0)
		for _, finding := range report.Findings {
			if finding.Blocking {
				blocking = append(blocking, finding)
			}
		}
		if len(blocking) == 0 {
			succeeded := store.StepStatusSucceeded
			_, err = s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Status: &succeeded, Payload: evidence})
			return checkout, err
		}
		if attempt >= maxRepairIterations || s.Repairer == nil {
			failed := store.StepStatusFailed
			message := fmt.Sprintf("%d release-blocking review finding(s) remain after %d repair attempt(s)", len(blocking), attempt)
			_, _ = s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, errors.New(message)
		}
		if _, err := s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Payload: evidence}); err != nil {
			return checkout, err
		}
		status = store.RunStatusRepairing
		if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
			return checkout, err
		}
		if err := s.Repairer.Repair(ctx, agent.RepairRequest{Repository: checkout.Path, BaseBranch: baseBranch, Findings: blocking, Attempt: attempt + 1}); err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			_, _ = s.Store.UpdateStep(context.Background(), run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
		checkout, err = s.Worktrees.CommitAll(ctx, checkout, fmt.Sprintf("fix: apply ReleasePlane review findings (attempt %d)", attempt+1))
		if err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			_, _ = s.Store.UpdateStep(context.Background(), run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
	}
}

func (s *Service) runSteps(ctx context.Context, run store.Run, directory, prefix string, steps []config.Step, environment map[string]string, output io.Writer) engine.PipelineResult {
	converted := make([]engine.Step, 0, len(steps))
	for _, step := range steps {
		needs := make([]string, len(step.Needs))
		for index, dependency := range step.Needs {
			needs[index] = prefix + ":" + dependency
		}
		command := runtimeCommand(step, directory, run.ID, environment)
		converted = append(converted, engine.Step{
			ID:               prefix + ":" + step.ID,
			Name:             step.Name,
			Command:          command,
			Needs:            needs,
			WorkingDirectory: directory,
			Timeout:          time.Duration(step.TimeoutSeconds) * time.Second,
			Required:         step.Required,
			Environment:      environment,
		})
	}
	executor := &persistingExecutor{base: s.Executor, store: s.Store, runID: run.ID}
	return (engine.PipelineRunner{Executor: executor, MaxParallel: 2, Output: output}).Run(ctx, converted)
}

func runtimeCommand(step config.Step, directory, runID string, environment map[string]string) string {
	keys := make([]string, 0, len(environment))
	for key := range environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	switch step.Runtime {
	case config.RuntimeDocker:
		name := safeContainerName("rp-" + runID + "-" + step.ID)
		arguments := fmt.Sprintf("docker run --rm --name %s --user %d:%d --volume %s --workdir /workspace",
			shellQuote(name), os.Getuid(), os.Getgid(), shellQuote(directory+":/workspace"))
		for _, key := range keys {
			arguments += " --env " + shellQuote(key)
		}
		return arguments + " -- " + shellQuote(step.Image) + " /bin/sh -lc " + shellQuote(step.Run)
	case config.RuntimeCompose:
		projectName := safeContainerName("rp-" + runID)
		arguments := fmt.Sprintf("docker compose --project-name %s run --rm --no-deps", shellQuote(projectName))
		for _, key := range keys {
			arguments += " --env " + shellQuote(key)
		}
		return arguments + " " + shellQuote(step.ComposeService) + " /bin/sh -lc " + shellQuote(step.Run)
	default:
		return step.Run
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func safeContainerName(value string) string {
	var builder strings.Builder
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-' || character == '_' || character == '.' {
			builder.WriteRune(character)
		} else {
			builder.WriteByte('-')
		}
	}
	result := builder.String()
	if len(result) > 63 {
		result = result[:63]
	}
	return result
}

func (s *Service) runDeployment(ctx context.Context, run store.Run, checkout worktree.Checkout, environment string, deployment config.Deployment, deploymentSHA, testedTree string, output io.Writer) error {
	stepID := "deploy:" + environment
	if deployment.Adapter == config.DeploymentAdapterWebhook {
		running := store.StepStatusRunning
		if _, err := s.Store.UpdateStep(ctx, run.ID, stepID, store.StepUpdate{Status: &running}); err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, deployment.URL, strings.NewReader(`{"runId":"`+run.ID+`","sha":"`+deploymentSHA+`","testedTree":"`+testedTree+`"}`))
		if err == nil {
			request.Header.Set("Content-Type", "application/json")
			var response *http.Response
			response, err = s.HTTPClient.Do(request)
			if err == nil {
				defer response.Body.Close()
				if response.StatusCode < 200 || response.StatusCode >= 300 {
					err = fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
				}
			}
		}
		return s.finishCustomStep(ctx, run.ID, stepID, err, StepEvidence{})
	}
	result := (&persistingExecutor{base: s.Executor, store: s.Store, runID: run.ID}).Run(ctx, engine.Step{
		ID:               stepID,
		Name:             "Deploy " + environment,
		Command:          deployment.Run,
		WorkingDirectory: checkout.Path,
		Environment: map[string]string{
			"RELEASEPLANE_RUN_ID":      run.ID,
			"RELEASEPLANE_ENVIRONMENT": environment,
			"RELEASEPLANE_DEPLOY_SHA":  deploymentSHA,
			"RELEASEPLANE_TESTED_TREE": testedTree,
		},
		Timeout:  30 * time.Minute,
		Required: true,
	}, output)
	if result.Status != engine.StepSucceeded {
		return fmt.Errorf("deployment command failed: %s", result.Error)
	}
	return nil
}

func (s *Service) finishCustomStep(ctx context.Context, runID, stepID string, stepErr error, evidence StepEvidence) error {
	payload, _ := json.Marshal(evidence)
	status := store.StepStatusSucceeded
	message := ""
	if stepErr != nil {
		status = store.StepStatusFailed
		message = stepErr.Error()
	}
	_, updateErr := s.Store.UpdateStep(ctx, runID, stepID, store.StepUpdate{Status: &status, ErrorMessage: &message, Payload: payload})
	if updateErr != nil {
		return updateErr
	}
	return stepErr
}

func (s *Service) awaitApproval(ctx context.Context, run store.Run, environment string) error {
	approvalID, _ := newID("approval")
	_, err := s.Store.CreateApproval(ctx, store.Approval{
		ID: approvalID, RunID: run.ID, Environment: environment,
		Status: store.ApprovalStatusPending, Payload: json.RawMessage(`{"reason":"production deployment"}`),
	})
	if err != nil {
		return err
	}
	status := store.RunStatusAwaitingApproval
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		approval, err := s.Store.GetApproval(ctx, approvalID)
		if err != nil {
			return err
		}
		switch approval.Status {
		case store.ApprovalStatusApproved:
			return nil
		case store.ApprovalStatusRejected, store.ApprovalStatusCancelled:
			return fmt.Errorf("deployment approval was %s", approval.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Service) succeedRun(ctx context.Context, runID, event string) error {
	status := store.RunStatusSucceeded
	run, err := s.Store.UpdateRun(ctx, runID, store.RunUpdate{Status: &status})
	if err != nil {
		return err
	}
	return s.appendEvent(ctx, run.ProjectID, run.ID, event, map[string]string{"status": "succeeded"})
}

func (s *Service) failRun(ctx context.Context, runID string, runErr error) {
	if runErr == nil {
		return
	}
	run, getErr := s.Store.GetRun(context.Background(), runID)
	if getErr != nil || run.Status.IsTerminal() {
		return
	}
	status := store.RunStatusFailed
	if errors.Is(runErr, context.Canceled) {
		status = store.RunStatusCancelled
	}
	message := runErr.Error()
	_, _ = s.Store.UpdateRun(context.Background(), runID, store.RunUpdate{Status: &status, ErrorMessage: &message})
	_ = s.appendEvent(context.Background(), run.ProjectID, run.ID, "run."+string(status), map[string]string{"error": message})
}

func (s *Service) appendEvent(ctx context.Context, projectID, runID, eventType string, payload any) error {
	data, _ := json.Marshal(payload)
	_, err := s.Store.AppendEvent(ctx, store.Event{ProjectID: projectID, RunID: runID, Type: eventType, Payload: data})
	return err
}

func (s *Service) openLog(runID string) (io.Writer, func()) {
	if s.ArtifactsRoot == "" {
		return io.Discard, func() {}
	}
	directory := filepath.Join(s.ArtifactsRoot, runID)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return io.Discard, func() {}
	}
	file, err := os.OpenFile(filepath.Join(directory, "run.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return io.Discard, func() {}
	}
	return file, func() { _ = file.Close() }
}

func buildStoreSteps(runID, intent, environment string, manifest *config.Manifest) []store.Step {
	steps := make([]store.Step, 0)
	position := 0
	if manifest.Pipeline.Review != nil && manifest.Pipeline.Review.Provider == config.ReviewProviderCodex {
		steps = append(steps, store.Step{RunID: runID, ID: "review", Name: "Codex review", Position: position, Status: store.StepStatusQueued, Required: true})
		position++
	}
	if intent == "validate" || intent == "ship" {
		for _, check := range manifest.Pipeline.Checks {
			name := check.Name
			if name == "" {
				name = check.ID
			}
			steps = append(steps, store.Step{RunID: runID, ID: "check:" + check.ID, Name: name, Position: position, Status: store.StepStatusQueued, Required: check.Required})
			position++
		}
	}
	if intent == "ship" {
		deployment := manifest.Deployments[environment]
		steps = append(steps, store.Step{RunID: runID, ID: "deploy:" + environment, Name: "Deploy " + environment, Position: position, Status: store.StepStatusQueued, Required: true})
		position++
		for _, verify := range deployment.Verify {
			name := verify.Name
			if name == "" {
				name = verify.ID
			}
			steps = append(steps, store.Step{RunID: runID, ID: "verify:" + verify.ID, Name: name, Position: position, Status: store.StepStatusQueued, Required: verify.Required})
			position++
		}
	}
	return steps
}

func requiresApproval(deployment config.Deployment, policy config.Policy) bool {
	if deployment.Approval == config.ApprovalNever {
		return false
	}
	if deployment.Approval == config.ApprovalAlways {
		return true
	}
	return policy.Autonomy != config.AutonomyAutopilot
}

func loadManifest(root string) (*config.Manifest, string, error) {
	path := config.ManifestPath(root)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("read manifest: %w", err)
	}
	return parseManifest(data)
}

func parseManifest(data []byte) (*config.Manifest, string, error) {
	manifest, err := config.Parse(data)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(data)
	return manifest, hex.EncodeToString(digest[:]), nil
}

func newID(prefix string) (string, error) {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(buffer), nil
}

type persistingExecutor struct {
	base  engine.Executor
	store *store.Store
	runID string
}

func (e *persistingExecutor) Run(ctx context.Context, step engine.Step, output io.Writer) engine.StepResult {
	running := store.StepStatusRunning
	if _, err := e.store.UpdateStep(ctx, e.runID, step.ID, store.StepUpdate{Status: &running}); err != nil {
		return engine.StepResult{StepID: step.ID, Status: engine.StepFailed, ExitCode: -1, Error: err.Error()}
	}
	result := e.base.Run(ctx, step, output)
	status := mapStepStatus(result.Status)
	message := result.Error
	payload, _ := json.Marshal(StepEvidence{ExitCode: result.ExitCode, Output: result.Output})
	if _, err := e.store.UpdateStep(context.Background(), e.runID, step.ID, store.StepUpdate{Status: &status, ErrorMessage: &message, Payload: payload}); err != nil {
		result.Status = engine.StepFailed
		result.Error = err.Error()
	}
	return result
}

func mapStepStatus(status engine.StepStatus) store.StepStatus {
	switch status {
	case engine.StepSucceeded:
		return store.StepStatusSucceeded
	case engine.StepSkipped:
		return store.StepStatusSkipped
	case engine.StepCancelled:
		return store.StepStatusCancelled
	default:
		return store.StepStatusFailed
	}
}
