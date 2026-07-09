package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

var activeRunStatuses = []RunStatus{
	RunStatusPreparing,
	RunStatusReviewing,
	RunStatusRepairing,
	RunStatusTesting,
	RunStatusAwaitingApproval,
	RunStatusMerging,
	RunStatusDeploying,
	RunStatusVerifying,
	RunStatusCancelling,
}

type interruptedRun struct {
	id        string
	projectID string
	status    RunStatus
}

// ReconcileAfterCrash marks every active run interrupted in a single
// transaction. It also interrupts running steps, cancels stale approvals, and
// appends an audit event containing the previous status. Queued work remains
// queued and no record is ever promoted to success.
func (s *Store) ReconcileAfterCrash(ctx context.Context, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "daemon restarted while the run was active"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin crash reconciliation: %w", err)
	}
	defer rollback(tx)

	placeholders := strings.TrimRight(strings.Repeat("?,", len(activeRunStatuses)), ",")
	args := make([]any, len(activeRunStatuses))
	for i, status := range activeRunStatuses {
		args[i] = string(status)
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id, project_id, status FROM runs WHERE status IN ("+placeholders+") ORDER BY id",
		args...)
	if err != nil {
		return 0, fmt.Errorf("find active runs: %w", err)
	}
	active := make([]interruptedRun, 0)
	for rows.Next() {
		var run interruptedRun
		var status string
		if err := rows.Scan(&run.id, &run.projectID, &status); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan active run: %w", err)
		}
		run.status = RunStatus(status)
		active = append(active, run)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("find active runs: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close active run rows: %w", err)
	}
	if len(active) == 0 {
		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("commit empty crash reconciliation: %w", err)
		}
		return 0, nil
	}

	now := s.clock()
	for _, run := range active {
		if _, err := tx.ExecContext(ctx, `UPDATE steps SET
			status = ?, error_message = CASE WHEN error_message = '' THEN ? ELSE error_message || '; ' || ? END,
			updated_at = ?, finished_at = COALESCE(finished_at, ?)
			WHERE run_id = ? AND status = ?`,
			string(StepStatusInterrupted), reason, reason, formatTime(now), formatTime(now),
			run.id, string(StepStatusRunning)); err != nil {
			return 0, fmt.Errorf("interrupt steps for run %q: %w", run.id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approvals SET
			status = ?, resolved_at = ?, resolved_by = ?,
			comment = CASE WHEN comment = '' THEN ? ELSE comment || '; ' || ? END
			WHERE run_id = ? AND status = ?`,
			string(ApprovalStatusCancelled), formatTime(now), "releaseplane/recovery",
			reason, reason, run.id, string(ApprovalStatusPending)); err != nil {
			return 0, fmt.Errorf("cancel approvals for run %q: %w", run.id, err)
		}
		result, err := tx.ExecContext(ctx, `UPDATE runs SET
			status = ?, error_message = CASE WHEN error_message = '' THEN ? ELSE error_message || '; ' || ? END,
			updated_at = ?, finished_at = COALESCE(finished_at, ?)
			WHERE id = ? AND status = ?`,
			string(RunStatusInterrupted), reason, reason, formatTime(now), formatTime(now),
			run.id, string(run.status))
		if err != nil {
			return 0, fmt.Errorf("interrupt run %q: %w", run.id, err)
		}
		if err := requireOneRow(result, "run", run.id); err != nil {
			return 0, fmt.Errorf("%w: run %q changed during reconciliation", ErrConflict, run.id)
		}
		payload, err := json.Marshal(map[string]string{
			"previousStatus": string(run.status),
			"reason":         reason,
		})
		if err != nil {
			return 0, fmt.Errorf("encode interruption event: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(project_id, run_id, type, payload, created_at)
			VALUES (?, ?, ?, ?, ?)`, run.projectID, run.id, "run.interrupted", string(payload),
			formatTime(now)); err != nil {
			return 0, classifyWriteError("append interruption event", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit crash reconciliation: %w", err)
	}
	return int64(len(active)), nil
}

// ReconcileActiveRuns is an alias with scheduler-oriented naming.
func (s *Store) ReconcileActiveRuns(ctx context.Context, reason string) (int64, error) {
	return s.ReconcileAfterCrash(ctx, reason)
}
