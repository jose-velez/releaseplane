package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const projectColumns = `id, name, repository_path, manifest_path, default_branch, forge,
	payload, created_at, updated_at`

// CreateProject registers a project. IDs are caller-owned stable identifiers.
func (s *Store) CreateProject(ctx context.Context, project Project) (Project, error) {
	if strings.TrimSpace(project.ID) == "" || strings.TrimSpace(project.Name) == "" {
		return Project{}, fmt.Errorf("%w: project id and name are required", ErrInvalid)
	}
	if strings.TrimSpace(project.RepositoryPath) == "" {
		return Project{}, fmt.Errorf("%w: repository path is required", ErrInvalid)
	}
	if project.DefaultBranch == "" {
		project.DefaultBranch = "main"
	}
	if project.Forge == "" {
		project.Forge = "local"
	}
	payload, err := normalizeJSON(project.Payload)
	if err != nil {
		return Project{}, err
	}
	now := s.clock()
	project.CreatedAt = normalizeTime(project.CreatedAt, now)
	project.UpdatedAt = normalizeTime(project.UpdatedAt, project.CreatedAt)
	project.Payload = payload

	_, err = s.db.ExecContext(ctx, `INSERT INTO projects (
		id, name, repository_path, manifest_path, default_branch, forge,
		payload, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project.ID, project.Name, project.RepositoryPath, project.ManifestPath,
		project.DefaultBranch, project.Forge, string(project.Payload),
		formatTime(project.CreatedAt), formatTime(project.UpdatedAt))
	if err != nil {
		return Project{}, classifyWriteError("create project", err)
	}
	return project, nil
}

// UpdateProject replaces mutable project registration fields while preserving
// the original creation time. It is used when an operator explicitly
// re-approves a changed manifest or moves a local checkout.
func (s *Store) UpdateProject(ctx context.Context, project Project) (Project, error) {
	if strings.TrimSpace(project.ID) == "" || strings.TrimSpace(project.Name) == "" {
		return Project{}, fmt.Errorf("%w: project id and name are required", ErrInvalid)
	}
	if strings.TrimSpace(project.RepositoryPath) == "" {
		return Project{}, fmt.Errorf("%w: repository path is required", ErrInvalid)
	}
	current, err := s.GetProject(ctx, project.ID)
	if err != nil {
		return Project{}, err
	}
	if project.DefaultBranch == "" {
		project.DefaultBranch = "main"
	}
	if project.Forge == "" {
		project.Forge = "local"
	}
	payload, err := normalizeJSON(project.Payload)
	if err != nil {
		return Project{}, err
	}
	project.CreatedAt = current.CreatedAt
	project.UpdatedAt = s.clock()
	project.Payload = payload
	result, err := s.db.ExecContext(ctx, `UPDATE projects SET
		name = ?, repository_path = ?, manifest_path = ?, default_branch = ?,
		forge = ?, payload = ?, updated_at = ? WHERE id = ?`,
		project.Name, project.RepositoryPath, project.ManifestPath,
		project.DefaultBranch, project.Forge, string(project.Payload),
		formatTime(project.UpdatedAt), project.ID)
	if err != nil {
		return Project{}, classifyWriteError("update project", err)
	}
	if err := requireOneRow(result, "project", project.ID); err != nil {
		return Project{}, err
	}
	return project, nil
}

// GetProject returns one project by ID.
func (s *Store) GetProject(ctx context.Context, id string) (Project, error) {
	row := s.db.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id = ?", id)
	project, err := scanProject(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return Project{}, fmt.Errorf("%w: project %q", ErrNotFound, id)
		}
		return Project{}, fmt.Errorf("get project %q: %w", id, err)
	}
	return project, nil
}

// ListProjects returns all projects in deterministic name and ID order.
func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+projectColumns+" FROM projects ORDER BY name, id")
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()

	projects := make([]Project, 0)
	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, fmt.Errorf("scan project: %w", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return projects, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProject(row rowScanner) (Project, error) {
	var project Project
	var payload, createdAt, updatedAt string
	if err := row.Scan(
		&project.ID, &project.Name, &project.RepositoryPath, &project.ManifestPath,
		&project.DefaultBranch, &project.Forge, &payload, &createdAt, &updatedAt,
	); err != nil {
		return Project{}, err
	}
	var err error
	if project.CreatedAt, err = parseTime(createdAt); err != nil {
		return Project{}, err
	}
	if project.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return Project{}, err
	}
	project.Payload = json.RawMessage(payload)
	return project, nil
}

const runColumns = `id, project_id, status, trigger_name, base_sha, head_sha,
	tested_tree_sha, artifact_digest, merge_sha, error_message, payload,
	created_at, started_at, updated_at, finished_at`

// CreateRun creates a run and its initial steps in one transaction.
func (s *Store) CreateRun(ctx context.Context, run Run, steps ...Step) (Run, error) {
	if strings.TrimSpace(run.ID) == "" || strings.TrimSpace(run.ProjectID) == "" {
		return Run{}, fmt.Errorf("%w: run id and project id are required", ErrInvalid)
	}
	if run.Status == "" {
		run.Status = RunStatusQueued
	}
	if !validRunStatus(run.Status) {
		return Run{}, fmt.Errorf("%w: unknown run status %q", ErrInvalid, run.Status)
	}
	payload, err := normalizeJSON(run.Payload)
	if err != nil {
		return Run{}, err
	}
	now := s.clock()
	run.CreatedAt = normalizeTime(run.CreatedAt, now)
	run.UpdatedAt = normalizeTime(run.UpdatedAt, run.CreatedAt)
	run.StartedAt = normalizeOptionalTime(run.StartedAt)
	run.FinishedAt = normalizeOptionalTime(run.FinishedAt)
	if run.Status.IsActive() && run.StartedAt == nil {
		t := run.CreatedAt
		run.StartedAt = &t
	}
	if run.Status.IsTerminal() && run.FinishedAt == nil {
		t := run.UpdatedAt
		run.FinishedAt = &t
	}
	run.Payload = payload

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, fmt.Errorf("begin create run: %w", err)
	}
	defer rollback(tx)

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM projects WHERE id = ?", run.ProjectID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return Run{}, fmt.Errorf("%w: project %q", ErrNotFound, run.ProjectID)
		}
		return Run{}, fmt.Errorf("check run project: %w", err)
	}
	if err := insertRun(ctx, tx, run); err != nil {
		return Run{}, err
	}
	for i := range steps {
		step := steps[i]
		if step.RunID == "" {
			step.RunID = run.ID
		}
		if step.RunID != run.ID {
			return Run{}, fmt.Errorf("%w: step %q belongs to run %q, not %q", ErrInvalid, step.ID, step.RunID, run.ID)
		}
		if step.Position == 0 && i > 0 {
			step.Position = i
		}
		step, err = prepareStep(step, run.CreatedAt)
		if err != nil {
			return Run{}, err
		}
		if err := insertStep(ctx, tx, step); err != nil {
			return Run{}, err
		}
	}
	if run.Status == RunStatusSucceeded {
		var incomplete int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM steps
			WHERE run_id = ? AND required = 1 AND status <> ?`, run.ID, string(StepStatusSucceeded)).Scan(&incomplete); err != nil {
			return Run{}, fmt.Errorf("check required steps for new run %q: %w", run.ID, err)
		}
		if incomplete != 0 {
			return Run{}, fmt.Errorf("%w: succeeded run %q has %d incomplete required step(s)", ErrInvalid, run.ID, incomplete)
		}
	}
	if err := tx.Commit(); err != nil {
		return Run{}, fmt.Errorf("commit create run: %w", err)
	}
	return run, nil
}

func insertRun(ctx context.Context, tx *sql.Tx, run Run) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO runs (
		id, project_id, status, trigger_name, base_sha, head_sha, tested_tree_sha,
		artifact_digest, merge_sha, error_message, payload, created_at, started_at,
		updated_at, finished_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.ProjectID, string(run.Status), run.Trigger, run.BaseSHA, run.HeadSHA,
		run.TestedTreeSHA, run.ArtifactDigest, run.MergeSHA, run.ErrorMessage,
		string(run.Payload), formatTime(run.CreatedAt), formatOptionalTime(run.StartedAt),
		formatTime(run.UpdatedAt), formatOptionalTime(run.FinishedAt))
	return classifyWriteError("create run", err)
}

func prepareStep(step Step, fallbackTime time.Time) (Step, error) {
	if strings.TrimSpace(step.RunID) == "" || strings.TrimSpace(step.ID) == "" {
		return Step{}, fmt.Errorf("%w: step run id and id are required", ErrInvalid)
	}
	if step.Position < 0 || step.Attempt < 0 {
		return Step{}, fmt.Errorf("%w: step position and attempt cannot be negative", ErrInvalid)
	}
	if step.Status == "" {
		step.Status = StepStatusQueued
	}
	if !validStepStatus(step.Status) {
		return Step{}, fmt.Errorf("%w: unknown step status %q", ErrInvalid, step.Status)
	}
	payload, err := normalizeJSON(step.Payload)
	if err != nil {
		return Step{}, err
	}
	step.CreatedAt = normalizeTime(step.CreatedAt, fallbackTime)
	step.UpdatedAt = normalizeTime(step.UpdatedAt, step.CreatedAt)
	step.StartedAt = normalizeOptionalTime(step.StartedAt)
	step.FinishedAt = normalizeOptionalTime(step.FinishedAt)
	if step.Status == StepStatusRunning && step.StartedAt == nil {
		t := step.CreatedAt
		step.StartedAt = &t
	}
	if step.Status.IsTerminal() && step.FinishedAt == nil {
		t := step.UpdatedAt
		step.FinishedAt = &t
	}
	step.Payload = payload
	return step, nil
}

func insertStep(ctx context.Context, tx *sql.Tx, step Step) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO steps (
		run_id, id, name, position, status, attempt, required, error_message,
		payload, created_at, started_at, updated_at, finished_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		step.RunID, step.ID, step.Name, step.Position, string(step.Status), step.Attempt,
		step.Required, step.ErrorMessage, string(step.Payload), formatTime(step.CreatedAt),
		formatOptionalTime(step.StartedAt), formatTime(step.UpdatedAt), formatOptionalTime(step.FinishedAt))
	return classifyWriteError("create step", err)
}

// GetRun returns one run by ID.
func (s *Store) GetRun(ctx context.Context, id string) (Run, error) {
	return getRun(ctx, s.db, id)
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getRun(ctx context.Context, q queryRower, id string) (Run, error) {
	run, err := scanRun(q.QueryRowContext(ctx, "SELECT "+runColumns+" FROM runs WHERE id = ?", id))
	if err != nil {
		if err == sql.ErrNoRows {
			return Run{}, fmt.Errorf("%w: run %q", ErrNotFound, id)
		}
		return Run{}, fmt.Errorf("get run %q: %w", id, err)
	}
	return run, nil
}

// ListRuns returns newest runs first. Supplying a project ID filters the list.
func (s *Store) ListRuns(ctx context.Context, projectID ...string) ([]Run, error) {
	if len(projectID) > 1 {
		return nil, fmt.Errorf("%w: ListRuns accepts at most one project id", ErrInvalid)
	}
	query := "SELECT " + runColumns + " FROM runs"
	args := make([]any, 0, 1)
	if len(projectID) == 1 && projectID[0] != "" {
		query += " WHERE project_id = ?"
		args = append(args, projectID[0])
	}
	query += " ORDER BY created_at DESC, id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()

	runs := make([]Run, 0)
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	return runs, nil
}

// ListQueuedRuns returns durable work awaiting execution in FIFO order. The ID
// tie-breaker keeps startup recovery deterministic when timestamps match.
func (s *Store) ListQueuedRuns(ctx context.Context) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+runColumns+" FROM runs WHERE status = ? ORDER BY created_at, id",
		string(RunStatusQueued))
	if err != nil {
		return nil, fmt.Errorf("list queued runs: %w", err)
	}
	defer rows.Close()

	runs := make([]Run, 0)
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan queued run: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list queued runs: %w", err)
	}
	return runs, nil
}

func scanRun(row rowScanner) (Run, error) {
	var run Run
	var status, payload, createdAt, updatedAt string
	var startedAt, finishedAt sql.NullString
	if err := row.Scan(
		&run.ID, &run.ProjectID, &status, &run.Trigger, &run.BaseSHA, &run.HeadSHA,
		&run.TestedTreeSHA, &run.ArtifactDigest, &run.MergeSHA, &run.ErrorMessage,
		&payload, &createdAt, &startedAt, &updatedAt, &finishedAt,
	); err != nil {
		return Run{}, err
	}
	run.Status = RunStatus(status)
	run.Payload = json.RawMessage(payload)
	var err error
	if run.CreatedAt, err = parseTime(createdAt); err != nil {
		return Run{}, err
	}
	if run.StartedAt, err = parseOptionalTime(startedAt); err != nil {
		return Run{}, err
	}
	if run.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return Run{}, err
	}
	if run.FinishedAt, err = parseOptionalTime(finishedAt); err != nil {
		return Run{}, err
	}
	return run, nil
}

const stepColumns = `run_id, id, name, position, status, attempt, required,
	error_message, payload, created_at, started_at, updated_at, finished_at`

// GetStep returns one step from a run.
func (s *Store) GetStep(ctx context.Context, runID, stepID string) (Step, error) {
	return getStep(ctx, s.db, runID, stepID)
}

func getStep(ctx context.Context, q queryRower, runID, stepID string) (Step, error) {
	step, err := scanStep(q.QueryRowContext(ctx,
		"SELECT "+stepColumns+" FROM steps WHERE run_id = ? AND id = ?", runID, stepID))
	if err != nil {
		if err == sql.ErrNoRows {
			return Step{}, fmt.Errorf("%w: step %q in run %q", ErrNotFound, stepID, runID)
		}
		return Step{}, fmt.Errorf("get step %q in run %q: %w", stepID, runID, err)
	}
	return step, nil
}

// ListSteps returns steps in pipeline order.
func (s *Store) ListSteps(ctx context.Context, runID string) ([]Step, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+stepColumns+" FROM steps WHERE run_id = ? ORDER BY position, id", runID)
	if err != nil {
		return nil, fmt.Errorf("list steps for run %q: %w", runID, err)
	}
	defer rows.Close()

	steps := make([]Step, 0)
	for rows.Next() {
		step, err := scanStep(rows)
		if err != nil {
			return nil, fmt.Errorf("scan step for run %q: %w", runID, err)
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list steps for run %q: %w", runID, err)
	}
	return steps, nil
}

func scanStep(row rowScanner) (Step, error) {
	var step Step
	var status, payload, createdAt, updatedAt string
	var required int
	var startedAt, finishedAt sql.NullString
	if err := row.Scan(
		&step.RunID, &step.ID, &step.Name, &step.Position, &status, &step.Attempt,
		&required, &step.ErrorMessage, &payload, &createdAt, &startedAt, &updatedAt, &finishedAt,
	); err != nil {
		return Step{}, err
	}
	step.Status = StepStatus(status)
	step.Required = required != 0
	step.Payload = json.RawMessage(payload)
	var err error
	if step.CreatedAt, err = parseTime(createdAt); err != nil {
		return Step{}, err
	}
	if step.StartedAt, err = parseOptionalTime(startedAt); err != nil {
		return Step{}, err
	}
	if step.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return Step{}, err
	}
	if step.FinishedAt, err = parseOptionalTime(finishedAt); err != nil {
		return Step{}, err
	}
	return step, nil
}
