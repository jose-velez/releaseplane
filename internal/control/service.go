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
	"github.com/releaseplane/releaseplane/internal/secrets"
	"github.com/releaseplane/releaseplane/internal/store"
	"github.com/releaseplane/releaseplane/internal/worktree"
)

type Service struct {
	Store             *store.Store
	Scheduler         *engine.Scheduler
	Worktrees         worktree.Manager
	Reviewer          agent.Reviewer
	Repairer          agent.Repairer
	Executor          engine.Executor
	ArtifactsRoot     string
	HTTPClient        *http.Client
	GitHub            forge.GitHub
	Secrets           secrets.Resolver
	SandboxHostChecks bool

	mu           sync.Mutex
	rootCtx      context.Context
	rootCancel   context.CancelFunc
	cancels      map[string]context.CancelFunc
	workers      sync.WaitGroup
	shuttingDown bool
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
	Intent          string           `json:"intent"`
	Branch          string           `json:"branch"`
	Environment     string           `json:"environment"`
	RequestedBy     string           `json:"requestedBy,omitempty"`
	ForceApproval   bool             `json:"forceApproval,omitempty"`
	HeadSHA         string           `json:"headSha"`
	RepositoryPath  string           `json:"repositoryPath"`
	OriginIdentity  string           `json:"originIdentity"`
	Forge           string           `json:"forge"`
	ProjectVersion  string           `json:"projectVersion"`
	ManifestVersion int              `json:"manifestVersion"`
	ManifestDigest  string           `json:"manifestDigest"`
	Manifest        *config.Manifest `json:"manifest"`
}

type ProjectMetadata struct {
	Approved       bool     `json:"approved"`
	ManifestDigest string   `json:"manifestDigest"`
	Environments   []string `json:"environments,omitempty"`
}

type StepEvidence struct {
	ExitCode     int                  `json:"exitCode,omitempty"`
	Output       string               `json:"output,omitempty"`
	Report       *agent.ReviewReport  `json:"report,omitempty"`
	Reports      []agent.ReviewReport `json:"reports,omitempty"`
	RepairBranch string               `json:"repairBranch,omitempty"`
}

func NewService(database *store.Store, scheduler *engine.Scheduler, worktrees worktree.Manager, artifactsRoot string) *Service {
	return NewServiceContext(context.Background(), database, scheduler, worktrees, artifactsRoot)
}

// NewServiceContext creates a service whose worker tree is rooted in parent.
// Shutdown cancels this tree and waits for every worker before the store may be
// closed by the caller.
func NewServiceContext(parent context.Context, database *store.Store, scheduler *engine.Scheduler, worktrees worktree.Manager, artifactsRoot string) *Service {
	if parent == nil {
		parent = context.Background()
	}
	rootCtx, rootCancel := context.WithCancel(parent)
	return &Service{
		Store:         database,
		Scheduler:     scheduler,
		Worktrees:     worktrees,
		Reviewer:      agent.CodexReviewer{},
		Repairer:      agent.CodexRepairer{},
		Executor:      engine.ShellExecutor{},
		ArtifactsRoot: artifactsRoot,
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		GitHub:            forge.GitHub{},
		Secrets:           secrets.LocalResolver{},
		SandboxHostChecks: true,
		rootCtx:           rootCtx,
		rootCancel:        rootCancel,
		cancels:           make(map[string]context.CancelFunc),
	}
}

func (s *Service) RegisterProject(ctx context.Context, root string, approve bool) (store.Project, error) {
	identity, err := s.Worktrees.Identity(ctx, root)
	if err != nil {
		return store.Project{}, err
	}
	absolute := identity.CanonicalPath
	manifest, digest, err := loadManifest(absolute)
	if err != nil {
		return store.Project{}, err
	}
	environments := make([]string, 0, len(manifest.Deployments))
	for environment := range manifest.Deployments {
		environments = append(environments, environment)
	}
	sort.Strings(environments)
	metadata := ProjectMetadata{Approved: approve, ManifestDigest: digest, Environments: environments}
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
	if _, lookupErr := s.Store.GetProject(ctx, project.ID); lookupErr == nil {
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
	repositoryIdentity, err := s.Worktrees.Identity(ctx, project.RepositoryPath)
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
	if project.Forge != string(manifest.Project.Forge) {
		return store.Run{}, fmt.Errorf("project forge changed from %q to %q; add the project again before creating a run", project.Forge, manifest.Project.Forge)
	}
	if err := authorizeIntent(manifest.Policy.Autonomy, input.Intent); err != nil {
		return store.Run{}, err
	}
	environment := input.Environment
	if input.Intent == "ship" {
		if environment == "" {
			if _, exists := manifest.Deployments["production"]; exists {
				environment = "production"
			} else if len(manifest.Deployments) == 1 {
				for configured := range manifest.Deployments {
					environment = configured
				}
			}
		}
		if environment == "" {
			configured := make([]string, 0, len(manifest.Deployments))
			for name := range manifest.Deployments {
				configured = append(configured, name)
			}
			sort.Strings(configured)
			if len(configured) == 0 {
				return store.Run{}, fmt.Errorf("ship requires an environment and this project has no deployments")
			}
			return store.Run{}, fmt.Errorf("ship requires an environment; configured targets: %s", strings.Join(configured, ", "))
		}
		if _, exists := manifest.Deployments[environment]; !exists {
			return store.Run{}, fmt.Errorf("deployment environment %q is not configured", environment)
		}
	}
	metadata := RunMetadata{
		Intent: input.Intent, Branch: branch, Environment: environment,
		RequestedBy: input.RequestedBy, ForceApproval: input.ForceApproval,
		HeadSHA: headSHA, RepositoryPath: repositoryIdentity.CanonicalPath,
		OriginIdentity: repositoryIdentity.OriginIdentity, Forge: project.Forge,
		ProjectVersion: projectVersion(project), ManifestVersion: manifest.Version,
		ManifestDigest: digest, Manifest: manifest,
	}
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

// ResumeQueuedRuns restarts durable work that had not begun when the previous
// daemon exited. Store ordering is FIFO so older release requests are started
// before newer ones.
func (s *Service) ResumeQueuedRuns(ctx context.Context) (int, error) {
	runs, err := s.Store.ListQueuedRuns(ctx)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return started, err
		}
		if s.start(run.ID) {
			started++
		}
	}
	return started, nil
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

func (s *Service) start(runID string) bool {
	s.mu.Lock()
	if s.shuttingDown || s.rootCtx.Err() != nil {
		s.shuttingDown = true
		s.mu.Unlock()
		return false
	}
	if _, exists := s.cancels[runID]; exists {
		s.mu.Unlock()
		return false
	}
	runCtx, cancel := context.WithCancel(s.rootCtx)
	s.cancels[runID] = cancel
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				s.failRun(runCtx, runID, fmt.Errorf("release worker panicked: %v", recovered))
			}
			s.mu.Lock()
			delete(s.cancels, runID)
			s.mu.Unlock()
			cancel()
		}()
		s.execute(runCtx, runID)
	}()
	return true
}

// Shutdown stops new workers, cancels all active worker/process trees, and
// waits for their cleanup to finish. Callers must not close Store until this
// returns nil. If ctx expires, Shutdown can be called again to continue waiting.
func (s *Service) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return errors.New("shutdown context is required")
	}
	s.mu.Lock()
	if !s.shuttingDown {
		s.shuttingDown = true
		s.rootCancel()
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) execute(ctx context.Context, runID string) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	var metadata RunMetadata
	if err := json.Unmarshal(run.Payload, &metadata); err != nil {
		s.failRun(ctx, runID, err)
		return
	}
	if err := validateRunMetadata(metadata); err != nil {
		s.failRun(ctx, runID, err)
		return
	}
	manifest := metadata.Manifest

	err = s.Scheduler.Execute(ctx, engine.Job{
		ProjectID:   run.ProjectID,
		Environment: metadata.Environment,
		Weight:      manifest.Policy.ResourceWeight,
		Run: func(jobCtx context.Context) error {
			project, err := s.verifiedProject(jobCtx, run.ProjectID, metadata)
			if err != nil {
				return err
			}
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
	defer s.removeCheckout(ctx, reviewCheckout)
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
	repairPerformed := reviewCheckout.Revision != metadata.HeadSHA
	repairBranch := ""
	if repairPerformed {
		repairBranch, err = s.Worktrees.PreserveRepairRevision(ctx, project.RepositoryPath, run.ID, reviewCheckout.Revision)
		if err != nil {
			return err
		}
		reviewStep, err := s.Store.GetStep(ctx, run.ID, "review")
		if err != nil {
			return err
		}
		var evidence StepEvidence
		if err := json.Unmarshal(reviewStep.Payload, &evidence); err != nil {
			return fmt.Errorf("decode review evidence: %w", err)
		}
		evidence.RepairBranch = repairBranch
		payload, _ := json.Marshal(evidence)
		if _, err := s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Payload: payload}); err != nil {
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
	defer s.removeCheckout(ctx, checkout)

	status = store.RunStatusTesting
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	checkResult := s.runSteps(ctx, run, checkout.Path, "check", manifest.Pipeline.Checks, nil, logWriter)
	if checkResult.Status != engine.PipelineSucceeded {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("required validation checks did not pass")
	}
	cleanAfterChecks, err := s.Worktrees.IsClean(ctx, checkout.Path)
	if err != nil {
		return err
	}
	if !cleanAfterChecks {
		return fmt.Errorf("validation steps modified tracked or untracked source files; deployment evidence is invalid")
	}
	artifactDigest := "source-tree:" + candidate.Tree
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{TestedTreeSHA: &candidate.Tree, ArtifactDigest: &artifactDigest}); err != nil {
		return err
	}
	if metadata.Intent == "validate" {
		return s.succeedRun(ctx, run.ID, "run.validation_succeeded")
	}
	if manifest.Project.Forge != config.ForgeGitHub {
		return fmt.Errorf("ship requires project.forge %q; forge %q supports review and validate only", config.ForgeGitHub, manifest.Project.Forge)
	}
	if metadata.Branch == project.DefaultBranch {
		return fmt.Errorf("GitHub shipping requires a feature branch; %q is the protected default branch", project.DefaultBranch)
	}
	if err := s.GitHub.EnsureReady(ctx, project.RepositoryPath); err != nil {
		return err
	}
	if err := s.GitHub.PushRevision(ctx, project.RepositoryPath, reviewCheckout.Revision, metadata.Branch); err != nil {
		return err
	}
	pullRequest, err := s.GitHub.EnsurePullRequest(ctx, project.RepositoryPath, project.DefaultBranch, metadata.Branch,
		s.GitHub.CommitTitle(ctx, project.RepositoryPath, reviewCheckout.Revision),
		fmt.Sprintf("Validated locally by ReleasePlane.\n\nBase: `%s`\n\nHead: `%s`\n\nTested tree: `%s`", baseSHA, reviewCheckout.Revision, candidate.Tree))
	if err != nil {
		return err
	}
	if pullRequest.State != "OPEN" {
		return fmt.Errorf("pull request #%d is %s, expected OPEN", pullRequest.Number, pullRequest.State)
	}
	if pullRequest.HeadRefOID != reviewCheckout.Revision {
		return fmt.Errorf("pull request head %s does not match reviewed head %s", pullRequest.HeadRefOID, reviewCheckout.Revision)
	}
	if pullRequest.BaseRefName != project.DefaultBranch {
		return fmt.Errorf("pull request base %s does not match protected branch %s", pullRequest.BaseRefName, project.DefaultBranch)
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

	deployment := manifest.Deployments[metadata.Environment]
	if metadata.ForceApproval || repairPerformed || requiresApproval(deployment, manifest.Policy) {
		if err := s.awaitApproval(ctx, run, metadata.Environment, map[string]string{
			"reason":         "merge and production deployment",
			"base":           baseSHA,
			"head":           reviewCheckout.Revision,
			"testedTree":     candidate.Tree,
			"pullRequestUrl": pullRequest.URL,
			"repairBranch":   repairBranch,
		}); err != nil {
			return err
		}
	}
	// Approval can remain pending for an arbitrary amount of time. Re-check the
	// project registration and Git origin immediately before any merge or deploy
	// side effect so a queued run cannot be redirected while it waits.
	project, err = s.verifiedProject(ctx, run.ProjectID, metadata)
	if err != nil {
		return err
	}

	latestBase, err = s.GitHub.FetchBase(ctx, project.RepositoryPath, project.DefaultBranch)
	if err != nil {
		return err
	}
	if latestBase != baseSHA {
		return fmt.Errorf("base branch moved from %s to %s while awaiting approval; run again", baseSHA, latestBase)
	}
	status = store.RunStatusMerging
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		return err
	}
	mergeSHA, err := s.GitHub.Merge(ctx, project.RepositoryPath, pullRequest.Number, project.DefaultBranch, baseSHA, reviewCheckout.Revision)
	if err != nil {
		return err
	}
	if err := s.GitHub.FetchAndVerifyTree(ctx, project.RepositoryPath, project.DefaultBranch, mergeSHA, candidate.Tree); err != nil {
		return err
	}
	deployedSHA := mergeSHA
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{MergeSHA: &mergeSHA}); err != nil {
		return err
	}

	deployCheckout, err := s.Worktrees.Prepare(ctx, project.RepositoryPath, run.ID+"_deploy", mergeSHA)
	if err != nil {
		return err
	}
	defer s.removeCheckout(ctx, deployCheckout)
	deploymentAttemptID, err := newID("deployment")
	if err != nil {
		return err
	}
	startedPayload, _ := json.Marshal(map[string]string{"source": "local-control-plane", "attemptId": deploymentAttemptID, "idempotencyKey": deploymentAttemptID})
	if _, err := s.Store.CreateDeploymentReceipt(ctx, store.DeploymentReceipt{
		ID: deploymentAttemptID + "_started", RunID: run.ID, Environment: metadata.Environment,
		Adapter: string(deployment.Adapter), Status: store.DeploymentStatusStarted,
		BaseSHA: baseSHA, HeadSHA: reviewCheckout.Revision, TestedTreeSHA: candidate.Tree,
		ArtifactDigest: artifactDigest, MergeSHA: mergeSHA, Payload: startedPayload,
	}); err != nil {
		return err
	}
	status = store.RunStatusDeploying
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		cleanupCtx, cancel := boundedCleanupContext(ctx)
		_ = s.recordDeploymentOutcome(cleanupCtx, run, metadata.Environment, deployment, deploymentAttemptID, store.DeploymentStatusFailed, baseSHA, reviewCheckout.Revision, candidate.Tree, artifactDigest, mergeSHA, "", false, deploymentEvidence{}, err)
		cancel()
		return err
	}
	providerEvidence, err := s.runDeployment(ctx, run, deployCheckout, metadata.Environment, deployment, deploymentAttemptID, deployedSHA, candidate.Tree, logWriter)
	if err != nil {
		cleanupCtx, cancel := boundedCleanupContext(ctx)
		_ = s.recordDeploymentOutcome(cleanupCtx, run, metadata.Environment, deployment, deploymentAttemptID, store.DeploymentStatusFailed, baseSHA, reviewCheckout.Revision, candidate.Tree, artifactDigest, mergeSHA, "", false, providerEvidence, err)
		cancel()
		return err
	}
	status = store.RunStatusVerifying
	if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status}); err != nil {
		cleanupCtx, cancel := boundedCleanupContext(ctx)
		_ = s.recordDeploymentOutcome(cleanupCtx, run, metadata.Environment, deployment, deploymentAttemptID, store.DeploymentStatusInterrupted, baseSHA, reviewCheckout.Revision, candidate.Tree, artifactDigest, mergeSHA, deployedSHA, false, providerEvidence, err)
		cancel()
		return err
	}
	verifyEnvironment := map[string]string{
		"RELEASEPLANE_RUN_ID":        run.ID,
		"RELEASEPLANE_ENVIRONMENT":   metadata.Environment,
		"RELEASEPLANE_DEPLOY_SHA":    deployedSHA,
		"RELEASEPLANE_TESTED_TREE":   candidate.Tree,
		"RELEASEPLANE_DEPLOYMENT_ID": deploymentAttemptID,
	}
	verifyResult := s.runSteps(ctx, run, deployCheckout.Path, "verify", deployment.Verify, verifyEnvironment, logWriter)
	revisionProven := successfulRevisionProof(deployment.Verify, verifyResult)
	verified := verifyResult.Status == engine.PipelineSucceeded && revisionProven
	receiptStatus := store.DeploymentStatusSucceeded
	if !verified {
		receiptStatus = store.DeploymentStatusFailed
	}
	var verificationError error
	if !verified {
		if verifyResult.Status == engine.PipelineSucceeded && !revisionProven {
			verificationError = errors.New("deployment completed but no revision-proof verification step succeeded")
		} else {
			verificationError = errors.New("deployment completed but production verification failed")
		}
	}
	if err := s.recordDeploymentOutcome(ctx, run, metadata.Environment, deployment, deploymentAttemptID, receiptStatus, baseSHA, reviewCheckout.Revision, candidate.Tree, artifactDigest, mergeSHA, deployedSHA, verified, providerEvidence, verificationError); err != nil {
		return err
	}
	if !verified {
		return verificationError
	}
	return s.succeedRun(ctx, run.ID, "run.ship_succeeded")
}

func (s *Service) executeReview(ctx context.Context, run store.Run, baseBranch string, checkout worktree.Checkout, maxRepairIterations int) (worktree.Checkout, error) {
	running := store.StepStatusRunning
	if _, err := s.Store.UpdateStep(ctx, run.ID, "review", store.StepUpdate{Status: &running}); err != nil {
		return checkout, err
	}
	reports := make([]agent.ReviewReport, 0, maxRepairIterations+1)
	for attempt := 0; ; attempt++ {
		status := store.RunStatusReviewing
		if _, err := s.Store.UpdateRun(ctx, run.ID, store.RunUpdate{Status: &status, HeadSHA: &checkout.Revision}); err != nil {
			return checkout, err
		}
		report, err := s.Reviewer.Review(ctx, agent.ReviewRequest{Repository: checkout.Path, BaseBranch: baseBranch})
		if err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			s.updateStepForCleanup(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message})
			return checkout, err
		}
		reports = append(reports, report)
		evidence, _ := json.Marshal(StepEvidence{Report: &report, Reports: reports})
		blocking := make([]agent.Finding, 0)
		for _, finding := range report.Findings {
			if isReleaseBlockingFinding(finding) {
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
			s.updateStepForCleanup(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
		previousRevision := checkout.Revision
		repairedCheckout, err := s.Worktrees.CommitAll(ctx, checkout, fmt.Sprintf("fix: apply ReleasePlane review findings (attempt %d)", attempt+1))
		if err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			s.updateStepForCleanup(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
		changedPaths, err := s.Worktrees.ChangedPaths(ctx, repairedCheckout.Path, previousRevision, repairedCheckout.Revision)
		if err != nil {
			failed := store.StepStatusFailed
			message := err.Error()
			s.updateStepForCleanup(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
		if protected := protectedRepairPaths(changedPaths); len(protected) > 0 {
			err = fmt.Errorf("agent repair changed protected path(s): %s", strings.Join(protected, ", "))
			failed := store.StepStatusFailed
			message := err.Error()
			s.updateStepForCleanup(ctx, run.ID, "review", store.StepUpdate{Status: &failed, ErrorMessage: &message, Payload: evidence})
			return checkout, err
		}
		checkout = repairedCheckout
	}
}

func isReleaseBlockingFinding(finding agent.Finding) bool {
	return finding.Blocking || finding.Severity == agent.SeverityCritical || finding.Severity == agent.SeverityHigh
}

func protectedRepairPaths(paths []string) []string {
	protected := make([]string, 0)
	for _, path := range paths {
		clean := filepath.ToSlash(filepath.Clean(path))
		if isProtectedRepairPath(clean) {
			protected = append(protected, clean)
		}
	}
	sort.Strings(protected)
	return protected
}

func isProtectedRepairPath(path string) bool {
	if path == ".releaseplane" || strings.HasPrefix(path, ".releaseplane/") ||
		path == ".github" || strings.HasPrefix(path, ".github/") ||
		path == ".githooks" || strings.HasPrefix(path, ".githooks/") ||
		path == "scripts" || strings.HasPrefix(path, "scripts/") {
		return true
	}
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "makefile", "justfile", "taskfile", "taskfile.yml", "taskfile.yaml",
		"package.json", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock",
		"go.mod", "go.sum", "cargo.toml", "cargo.lock", "gemfile", "gemfile.lock",
		"pyproject.toml", "poetry.lock", "requirements.txt", "pipfile", "pipfile.lock",
		"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml",
		"bitbucket-pipelines.yml", ".gitlab-ci.yml":
		return true
	}
	return strings.HasPrefix(base, "dockerfile") ||
		strings.HasPrefix(base, "vitest.config.") ||
		strings.HasPrefix(base, "jest.config.") ||
		strings.HasPrefix(base, "playwright.config.")
}

func (s *Service) runSteps(ctx context.Context, run store.Run, directory, prefix string, steps []config.Step, environment map[string]string, output io.Writer) engine.PipelineResult {
	started := time.Now().UTC()
	converted := make([]engine.Step, 0, len(steps))
	for _, step := range steps {
		needs := make([]string, len(step.Needs))
		for index, dependency := range step.Needs {
			needs[index] = prefix + ":" + dependency
		}
		secretEnvironment, sensitiveValues, err := s.resolveSecretBindings(ctx, step.Secrets)
		if err != nil {
			stepID := prefix + ":" + step.ID
			failed := store.StepStatusFailed
			message := err.Error()
			s.updateStepForCleanup(ctx, run.ID, stepID, store.StepUpdate{Status: &failed, ErrorMessage: &message})
			finished := time.Now().UTC()
			return engine.PipelineResult{Status: engine.PipelineFailed, StartedAt: started, FinishedAt: finished, Steps: []engine.StepResult{{StepID: stepID, Status: engine.StepFailed, ExitCode: -1, Error: message, FinishedAt: finished}}}
		}
		stepEnvironment := buildStepEnvironment(step.Env, environment, secretEnvironment)
		inherit := []string(nil)
		if step.Runtime == config.RuntimeDocker || step.Runtime == config.RuntimeCompose {
			inherit = dockerClientEnvironment()
		}
		command := runtimeCommand(step, directory, run.ID, stepEnvironment)
		converted = append(converted, engine.Step{
			ID:                 prefix + ":" + step.ID,
			Name:               step.Name,
			Command:            command,
			Needs:              needs,
			WorkingDirectory:   directory,
			Timeout:            time.Duration(step.TimeoutSeconds) * time.Second,
			Required:           step.Required,
			Environment:        stepEnvironment,
			SensitiveValues:    sensitiveValues,
			InheritEnvironment: inherit,
			Sandbox:            hostSandboxPolicy(s.SandboxHostChecks, step, directory),
		})
	}
	executor := &persistingExecutor{base: s.Executor, store: s.Store, runID: run.ID}
	return (engine.PipelineRunner{Executor: executor, MaxParallel: 2, Output: output}).Run(ctx, converted)
}

func successfulRevisionProof(steps []config.Step, result engine.PipelineResult) bool {
	results := make(map[string]engine.StepStatus, len(result.Steps))
	for _, stepResult := range result.Steps {
		results[stepResult.StepID] = stepResult.Status
	}
	for _, step := range steps {
		if step.Proof == config.ProofRevision && results["verify:"+step.ID] == engine.StepSucceeded {
			return true
		}
	}
	return false
}

func hostSandboxPolicy(enabled bool, step config.Step, directory string) engine.SandboxPolicy {
	if !enabled || step.Runtime != config.RuntimeHost {
		return engine.SandboxPolicy{}
	}
	return engine.SandboxPolicy{
		Enabled:       true,
		AllowNetwork:  step.Network,
		ReadOnlyPaths: gitMetadataPaths(directory),
	}
}

func gitMetadataPaths(directory string) []string {
	dotGit := filepath.Join(directory, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		return []string{dotGit}
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return nil
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	gitDirValue := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDirValue == line || gitDirValue == "" {
		return nil
	}
	gitDir := gitDirValue
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(directory, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	paths := []string{gitDir}
	if commonData, commonErr := os.ReadFile(filepath.Join(gitDir, "commondir")); commonErr == nil {
		commonDir := strings.TrimSpace(string(commonData))
		if commonDir != "" {
			if !filepath.IsAbs(commonDir) {
				commonDir = filepath.Join(gitDir, commonDir)
			}
			commonDir = filepath.Clean(commonDir)
			if commonDir != gitDir {
				paths = append(paths, commonDir)
			}
		}
	}
	sort.Strings(paths)
	return paths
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
		if !step.Network {
			arguments += " --network none --pull never"
		}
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

func (s *Service) runDeployment(ctx context.Context, run store.Run, checkout worktree.Checkout, environment string, deployment config.Deployment, deploymentAttemptID, deploymentSHA, testedTree string, output io.Writer) (deploymentEvidence, error) {
	stepID := "deploy:" + environment
	secretEnvironment, sensitiveValues, secretErr := s.resolveSecretBindings(ctx, deployment.Secrets)
	if secretErr != nil {
		return deploymentEvidence{}, s.finishCustomStep(ctx, run.ID, stepID, secretErr, StepEvidence{})
	}
	deploymentControlEnvironment := map[string]string{
		"RELEASEPLANE_RUN_ID":        run.ID,
		"RELEASEPLANE_ENVIRONMENT":   environment,
		"RELEASEPLANE_DEPLOYMENT_ID": deploymentAttemptID,
		"RELEASEPLANE_DEPLOY_SHA":    deploymentSHA,
		"RELEASEPLANE_TESTED_TREE":   testedTree,
	}
	deploymentEnvironment := buildStepEnvironment(nil, deploymentControlEnvironment, secretEnvironment)
	if deployment.Adapter == config.DeploymentAdapterWebhook {
		running := store.StepStatusRunning
		if _, err := s.Store.UpdateStep(ctx, run.ID, stepID, store.StepUpdate{Status: &running}); err != nil {
			return deploymentEvidence{}, err
		}
		payload, err := json.Marshal(map[string]string{
			"runId":          run.ID,
			"environment":    environment,
			"deploymentId":   deploymentAttemptID,
			"idempotencyKey": deploymentAttemptID,
			"sha":            deploymentSHA,
			"testedTree":     testedTree,
		})
		if err != nil {
			return deploymentEvidence{}, s.finishCustomStep(ctx, run.ID, stepID, err, StepEvidence{})
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, deployment.URL, strings.NewReader(string(payload)))
		if err == nil {
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", deploymentAttemptID)
			request.Header.Set("X-ReleasePlane-Deployment-ID", deploymentAttemptID)
			if token := deploymentEnvironment["WEBHOOK_TOKEN"]; token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
			var response *http.Response
			response, err = s.HTTPClient.Do(request)
			if err == nil {
				defer response.Body.Close()
				if response.StatusCode < 200 || response.StatusCode >= 300 {
					err = fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
				}
			}
		}
		return deploymentEvidence{ProviderDeploymentID: deploymentAttemptID}, s.finishCustomStep(ctx, run.ID, stepID, err, StepEvidence{})
	}
	command := deployment.Run
	if deployment.Adapter == config.DeploymentAdapterDigitalOceanApp {
		command = digitalOceanAppDeploymentCommand(deployment.AppID, deployment.ForceRebuild)
	}
	result := (&persistingExecutor{base: s.Executor, store: s.Store, runID: run.ID}).Run(ctx, engine.Step{
		ID:                 stepID,
		Name:               "Deploy " + environment,
		Command:            command,
		WorkingDirectory:   checkout.Path,
		Environment:        deploymentEnvironment,
		SensitiveValues:    sensitiveValues,
		InheritEnvironment: privilegedDeploymentEnvironment(),
		Timeout:            30 * time.Minute,
		Required:           true,
	}, output)
	if result.Status != engine.StepSucceeded {
		return deploymentEvidence{}, fmt.Errorf("deployment command failed: %s", result.Error)
	}
	if deployment.Adapter == config.DeploymentAdapterDigitalOceanApp {
		evidence, err := parseDigitalOceanDeploymentEvidence(result.Output, deploymentSHA)
		if err != nil {
			return deploymentEvidence{}, s.finishCustomStep(ctx, run.ID, stepID, err, StepEvidence{ExitCode: result.ExitCode, Output: result.Output})
		}
		return evidence, nil
	}
	return deploymentEvidence{}, nil
}

func digitalOceanAppDeploymentCommand(appID string, forceRebuild bool) string {
	command := "doctl apps create-deployment " + shellQuote(appID) + " --wait --output json"
	if forceRebuild {
		command += " --force-rebuild"
	}
	return command
}

func (s *Service) resolveSecretBindings(ctx context.Context, bindings map[string]string) (map[string]string, []string, error) {
	resolved := make(map[string]string, len(bindings))
	values := make([]string, 0, len(bindings))
	if len(bindings) == 0 {
		return resolved, values, nil
	}
	if s.Secrets == nil {
		return nil, nil, errors.New("secret resolver is unavailable")
	}
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value, err := s.Secrets.Resolve(ctx, bindings[key])
		if err != nil {
			return nil, nil, fmt.Errorf("resolve secret for %s: %w", key, err)
		}
		resolved[key] = value
		values = append(values, value)
	}
	return resolved, values, nil
}

func cloneEnvironment(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func buildStepEnvironment(static, control, secrets map[string]string) map[string]string {
	result := cloneEnvironment(static)
	for key, value := range secrets {
		result[key] = value
	}
	// Control-plane provenance always wins even if a caller constructs a Step
	// without passing it through manifest validation.
	for key, value := range control {
		result[key] = value
	}
	return result
}

func dockerClientEnvironment() []string {
	return []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "SHELL", "USER", "LOGNAME", "DOCKER_HOST", "COLIMA_HOME"}
}

func privilegedDeploymentEnvironment() []string {
	return []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "SHELL", "USER", "LOGNAME", "SSH_AUTH_SOCK", "DOCKER_HOST", "COLIMA_HOME"}
}

func (s *Service) recordDeploymentOutcome(ctx context.Context, run store.Run, environment string, deployment config.Deployment, attemptID string, status store.DeploymentStatus, baseSHA, headSHA, testedTree, artifactDigest, mergeSHA, deployedSHA string, verified bool, providerEvidence deploymentEvidence, outcomeErr error) error {
	receiptID, err := newID("deployment")
	if err != nil {
		return err
	}
	payload := map[string]any{"source": "local-control-plane", "attemptId": attemptID}
	if providerEvidence.ProviderDeploymentID != "" {
		payload["providerDeploymentId"] = providerEvidence.ProviderDeploymentID
	}
	if len(providerEvidence.SourceRevisions) > 0 {
		payload["providerSourceRevisions"] = providerEvidence.SourceRevisions
	}
	if outcomeErr != nil {
		payload["error"] = outcomeErr.Error()
	}
	payloadData, _ := json.Marshal(payload)
	_, err = s.Store.CreateDeploymentReceipt(ctx, store.DeploymentReceipt{
		ID: receiptID, RunID: run.ID, Environment: environment, Adapter: string(deployment.Adapter), Status: status,
		BaseSHA: baseSHA, HeadSHA: headSHA, TestedTreeSHA: testedTree, ArtifactDigest: artifactDigest,
		MergeSHA: mergeSHA, DeployedSHA: deployedSHA, Verified: verified, Payload: payloadData,
	})
	return err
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

func (s *Service) awaitApproval(ctx context.Context, run store.Run, environment string, evidence map[string]string) error {
	approvalID, _ := newID("approval")
	payload, err := json.Marshal(evidence)
	if err != nil {
		return fmt.Errorf("encode approval evidence: %w", err)
	}
	_, err = s.Store.CreateApproval(ctx, store.Approval{
		ID: approvalID, RunID: run.ID, Environment: environment,
		Status: store.ApprovalStatusPending, Payload: payload,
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
	cleanupCtx, cancel := boundedCleanupContext(ctx)
	defer cancel()
	run, getErr := s.Store.GetRun(cleanupCtx, runID)
	if getErr != nil || run.Status.IsTerminal() {
		return
	}
	status := store.RunStatusFailed
	if errors.Is(runErr, context.Canceled) {
		status = store.RunStatusCancelled
	}
	message := runErr.Error()
	_, _ = s.Store.UpdateRun(cleanupCtx, runID, store.RunUpdate{Status: &status, ErrorMessage: &message})
	_ = s.appendEvent(cleanupCtx, run.ProjectID, run.ID, "run."+string(status), map[string]string{"error": message})
}

const cleanupTimeout = 5 * time.Second

func boundedCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.TODO()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

func (s *Service) removeCheckout(ctx context.Context, checkout worktree.Checkout) {
	cleanupCtx, cancel := boundedCleanupContext(ctx)
	defer cancel()
	_ = s.Worktrees.Remove(cleanupCtx, checkout)
}

func (s *Service) updateStepForCleanup(ctx context.Context, runID, stepID string, update store.StepUpdate) {
	cleanupCtx, cancel := boundedCleanupContext(ctx)
	defer cancel()
	_, _ = s.Store.UpdateStep(cleanupCtx, runID, stepID, update)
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

func authorizeIntent(autonomy config.Autonomy, intent string) error {
	switch autonomy {
	case config.AutonomyObserve:
		return fmt.Errorf("project autonomy %q does not permit agentic runs", autonomy)
	case config.AutonomyValidate, config.AutonomyPrepare:
		if intent == "ship" {
			return fmt.Errorf("project autonomy %q does not permit merge or deployment", autonomy)
		}
	case config.AutonomyShip, config.AutonomyAutopilot:
		return nil
	default:
		return fmt.Errorf("unsupported project autonomy %q", autonomy)
	}
	return nil
}

func validateRunMetadata(metadata RunMetadata) error {
	if metadata.Manifest == nil || metadata.ManifestDigest == "" || metadata.HeadSHA == "" {
		return errors.New("run is missing its immutable manifest snapshot")
	}
	if metadata.RepositoryPath == "" || metadata.OriginIdentity == "" || metadata.Forge == "" || metadata.ProjectVersion == "" {
		return errors.New("run is missing its immutable repository identity snapshot")
	}
	if metadata.ManifestVersion == 0 || metadata.Manifest.Version != metadata.ManifestVersion {
		return fmt.Errorf("run manifest version snapshot %d does not match embedded manifest version %d", metadata.ManifestVersion, metadata.Manifest.Version)
	}
	if string(metadata.Manifest.Project.Forge) != metadata.Forge {
		return fmt.Errorf("run forge snapshot %q does not match embedded manifest forge %q", metadata.Forge, metadata.Manifest.Project.Forge)
	}
	if err := config.Validate(metadata.Manifest); err != nil {
		return fmt.Errorf("run contains an invalid immutable manifest snapshot: %w", err)
	}
	return nil
}

func (s *Service) verifiedProject(ctx context.Context, projectID string, metadata RunMetadata) (store.Project, error) {
	project, err := s.Store.GetProject(ctx, projectID)
	if err != nil {
		return store.Project{}, err
	}
	if project.Forge != metadata.Forge {
		return store.Project{}, fmt.Errorf("project forge changed from run snapshot %q to %q; create a new run", metadata.Forge, project.Forge)
	}
	identity, err := s.Worktrees.Identity(ctx, project.RepositoryPath)
	if err != nil {
		return store.Project{}, err
	}
	if identity.CanonicalPath != metadata.RepositoryPath {
		return store.Project{}, fmt.Errorf("project repository path changed from run snapshot %q to %q; create a new run", metadata.RepositoryPath, identity.CanonicalPath)
	}
	if identity.OriginIdentity != metadata.OriginIdentity {
		return store.Project{}, errors.New("project origin identity changed after the run was created; create a new run")
	}
	if got := projectVersion(project); got != metadata.ProjectVersion {
		return store.Project{}, fmt.Errorf("project registration changed from run version %q to %q; create a new run", metadata.ProjectVersion, got)
	}
	var approval ProjectMetadata
	if err := json.Unmarshal(project.Payload, &approval); err != nil {
		return store.Project{}, fmt.Errorf("decode current project approval: %w", err)
	}
	if !approval.Approved || approval.ManifestDigest != metadata.ManifestDigest {
		return store.Project{}, errors.New("project approval or approved manifest changed after the run was created; create a new run")
	}
	return project, nil
}

func projectVersion(project store.Project) string {
	return project.UpdatedAt.UTC().Format(time.RFC3339Nano)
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
	cleanupCtx, cancel := boundedCleanupContext(ctx)
	defer cancel()
	if _, err := e.store.UpdateStep(cleanupCtx, e.runID, step.ID, store.StepUpdate{Status: &status, ErrorMessage: &message, Payload: payload}); err != nil {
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
