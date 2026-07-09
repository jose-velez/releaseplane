package store

import (
	"context"
	"database/sql"
	"fmt"
)

// UpdateRun applies a partial run update in a transaction.
func (s *Store) UpdateRun(ctx context.Context, runID string, update RunUpdate) (Run, error) {
	run, _, err := s.UpdateRunAndSteps(ctx, runID, update)
	return run, err
}

// UpdateStep applies a partial step update in a transaction.
func (s *Store) UpdateStep(ctx context.Context, runID, stepID string, update StepUpdate) (Step, error) {
	update.ID = stepID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Step{}, fmt.Errorf("begin update step: %w", err)
	}
	defer rollback(tx)

	step, err := s.updateStepTx(ctx, tx, runID, update)
	if err != nil {
		return Step{}, err
	}
	if err := tx.Commit(); err != nil {
		return Step{}, fmt.Errorf("commit update step: %w", err)
	}
	return step, nil
}

// UpdateRunAndSteps atomically applies step transitions and a run transition.
// If any record is invalid or missing, every change is rolled back. Steps are
// applied first so a run may become succeeded only after all required steps are
// durably succeeded in the same transaction.
func (s *Store) UpdateRunAndSteps(
	ctx context.Context,
	runID string,
	runUpdate RunUpdate,
	stepUpdates ...StepUpdate,
) (Run, []Step, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, nil, fmt.Errorf("begin update run and steps: %w", err)
	}
	defer rollback(tx)

	updatedSteps := make([]Step, 0, len(stepUpdates))
	for _, update := range stepUpdates {
		if update.ID == "" {
			return Run{}, nil, fmt.Errorf("%w: step update id is required", ErrInvalid)
		}
		step, err := s.updateStepTx(ctx, tx, runID, update)
		if err != nil {
			return Run{}, nil, err
		}
		updatedSteps = append(updatedSteps, step)
	}

	run, err := s.updateRunTx(ctx, tx, runID, runUpdate)
	if err != nil {
		return Run{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, nil, fmt.Errorf("commit update run and steps: %w", err)
	}
	return run, updatedSteps, nil
}

func (s *Store) updateRunTx(ctx context.Context, tx *sql.Tx, runID string, update RunUpdate) (Run, error) {
	run, err := getRun(ctx, tx, runID)
	if err != nil {
		return Run{}, err
	}
	oldStatus := run.Status
	if update.Status != nil {
		if !validRunStatus(*update.Status) {
			return Run{}, fmt.Errorf("%w: unknown run status %q", ErrInvalid, *update.Status)
		}
		if oldStatus.IsTerminal() && *update.Status != oldStatus {
			return Run{}, fmt.Errorf("%w: terminal run %q cannot transition from %q to %q", ErrConflict, runID, oldStatus, *update.Status)
		}
		run.Status = *update.Status
	}
	if update.Trigger != nil {
		run.Trigger = *update.Trigger
	}
	if update.BaseSHA != nil {
		run.BaseSHA = *update.BaseSHA
	}
	if update.HeadSHA != nil {
		run.HeadSHA = *update.HeadSHA
	}
	if update.TestedTreeSHA != nil {
		run.TestedTreeSHA = *update.TestedTreeSHA
	}
	if update.ArtifactDigest != nil {
		run.ArtifactDigest = *update.ArtifactDigest
	}
	if update.MergeSHA != nil {
		run.MergeSHA = *update.MergeSHA
	}
	if update.ErrorMessage != nil {
		run.ErrorMessage = *update.ErrorMessage
	}
	if update.Payload != nil {
		run.Payload, err = normalizeJSON(update.Payload)
		if err != nil {
			return Run{}, err
		}
	}
	if update.StartedAt != nil {
		run.StartedAt = normalizeOptionalTime(update.StartedAt)
	}
	if update.FinishedAt != nil {
		run.FinishedAt = normalizeOptionalTime(update.FinishedAt)
	}

	now := s.clock()
	if run.Status.IsActive() && run.StartedAt == nil {
		run.StartedAt = &now
	}
	if run.Status.IsTerminal() && run.FinishedAt == nil {
		run.FinishedAt = &now
	}
	if run.Status == RunStatusSucceeded && oldStatus != RunStatusSucceeded {
		var incomplete int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM steps
			WHERE run_id = ? AND required = 1 AND status <> ?`, runID, string(StepStatusSucceeded)).Scan(&incomplete); err != nil {
			return Run{}, fmt.Errorf("check required steps for run %q: %w", runID, err)
		}
		if incomplete != 0 {
			return Run{}, fmt.Errorf("%w: run %q has %d incomplete required step(s)", ErrConflict, runID, incomplete)
		}
	}
	run.UpdatedAt = now

	result, err := tx.ExecContext(ctx, `UPDATE runs SET
		status = ?, trigger_name = ?, base_sha = ?, head_sha = ?, tested_tree_sha = ?,
		artifact_digest = ?, merge_sha = ?, error_message = ?, payload = ?,
		started_at = ?, updated_at = ?, finished_at = ?
		WHERE id = ?`,
		string(run.Status), run.Trigger, run.BaseSHA, run.HeadSHA, run.TestedTreeSHA,
		run.ArtifactDigest, run.MergeSHA, run.ErrorMessage, string(run.Payload),
		formatOptionalTime(run.StartedAt), formatTime(run.UpdatedAt),
		formatOptionalTime(run.FinishedAt), run.ID)
	if err != nil {
		return Run{}, classifyWriteError("update run", err)
	}
	if err := requireOneRow(result, "run", run.ID); err != nil {
		return Run{}, err
	}
	return run, nil
}

func (s *Store) updateStepTx(ctx context.Context, tx *sql.Tx, runID string, update StepUpdate) (Step, error) {
	step, err := getStep(ctx, tx, runID, update.ID)
	if err != nil {
		return Step{}, err
	}
	run, err := getRun(ctx, tx, runID)
	if err != nil {
		return Step{}, err
	}
	oldStatus := step.Status
	if update.Status != nil {
		if !validStepStatus(*update.Status) {
			return Step{}, fmt.Errorf("%w: unknown step status %q", ErrInvalid, *update.Status)
		}
		if run.Status.IsTerminal() && *update.Status != oldStatus {
			return Step{}, fmt.Errorf("%w: cannot transition a step in terminal run %q", ErrConflict, runID)
		}
		if oldStatus.IsTerminal() && *update.Status != oldStatus {
			return Step{}, fmt.Errorf("%w: terminal step %q cannot transition from %q to %q", ErrConflict, step.ID, oldStatus, *update.Status)
		}
		step.Status = *update.Status
	}
	if update.Name != nil {
		step.Name = *update.Name
	}
	if update.Position != nil {
		if *update.Position < 0 {
			return Step{}, fmt.Errorf("%w: step position cannot be negative", ErrInvalid)
		}
		step.Position = *update.Position
	}
	if update.Attempt != nil {
		if *update.Attempt < 0 {
			return Step{}, fmt.Errorf("%w: step attempt cannot be negative", ErrInvalid)
		}
		step.Attempt = *update.Attempt
	}
	if update.Required != nil {
		step.Required = *update.Required
	}
	if update.ErrorMessage != nil {
		step.ErrorMessage = *update.ErrorMessage
	}
	if update.Payload != nil {
		step.Payload, err = normalizeJSON(update.Payload)
		if err != nil {
			return Step{}, err
		}
	}
	if update.StartedAt != nil {
		step.StartedAt = normalizeOptionalTime(update.StartedAt)
	}
	if update.FinishedAt != nil {
		step.FinishedAt = normalizeOptionalTime(update.FinishedAt)
	}

	now := s.clock()
	if step.Status == StepStatusRunning && step.StartedAt == nil {
		step.StartedAt = &now
	}
	if step.Status.IsTerminal() && step.FinishedAt == nil {
		step.FinishedAt = &now
	}
	step.UpdatedAt = now

	result, err := tx.ExecContext(ctx, `UPDATE steps SET
		name = ?, position = ?, status = ?, attempt = ?, required = ?, error_message = ?,
		payload = ?, started_at = ?, updated_at = ?, finished_at = ?
		WHERE run_id = ? AND id = ?`,
		step.Name, step.Position, string(step.Status), step.Attempt, step.Required,
		step.ErrorMessage, string(step.Payload), formatOptionalTime(step.StartedAt),
		formatTime(step.UpdatedAt), formatOptionalTime(step.FinishedAt), runID, step.ID)
	if err != nil {
		return Step{}, classifyWriteError("update step", err)
	}
	if err := requireOneRow(result, "step", step.ID); err != nil {
		return Step{}, err
	}
	return step, nil
}

func requireOneRow(result sql.Result, kind, id string) error {
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read %s update count: %w", kind, err)
	}
	if count != 1 {
		return fmt.Errorf("%w: %s %q", ErrNotFound, kind, id)
	}
	return nil
}
