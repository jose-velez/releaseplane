package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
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
		if err := appendInterruptedDeploymentRecoveries(ctx, tx, run.id, reason, now); err != nil {
			return 0, err
		}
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

type startedDeploymentAttempt struct {
	receipt DeploymentReceipt
	attempt string
}

func appendInterruptedDeploymentRecoveries(ctx context.Context, tx *sql.Tx, runID, reason string, now time.Time) error {
	rows, err := tx.QueryContext(ctx,
		"SELECT "+receiptColumns+" FROM deployment_receipts WHERE run_id = ? ORDER BY created_at, id",
		runID)
	if err != nil {
		return fmt.Errorf("find deployment receipts for interrupted run %q: %w", runID, err)
	}
	receipts := make([]DeploymentReceipt, 0)
	for rows.Next() {
		receipt, scanErr := scanReceipt(rows)
		if scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan deployment receipt for interrupted run %q: %w", runID, scanErr)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("find deployment receipts for interrupted run %q: %w", runID, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close deployment receipts for interrupted run %q: %w", runID, err)
	}

	started := make([]startedDeploymentAttempt, 0)
	terminal := make(map[string]bool)
	for _, receipt := range receipts {
		attempt := deploymentAttemptID(receipt)
		key := deploymentAttemptKey(receipt, attempt)
		if receipt.Status == DeploymentStatusStarted {
			started = append(started, startedDeploymentAttempt{receipt: receipt, attempt: attempt})
			continue
		}
		terminal[key] = true
	}

	for _, open := range started {
		if terminal[deploymentAttemptKey(open.receipt, open.attempt)] {
			continue
		}
		payload, err := json.Marshal(map[string]string{
			"source":           "releaseplane/recovery",
			"attemptId":        open.attempt,
			"reason":           reason,
			"startedReceiptId": open.receipt.ID,
		})
		if err != nil {
			return fmt.Errorf("encode interrupted deployment recovery for run %q: %w", runID, err)
		}
		recoveryID := open.receipt.ID + "_recovery_interrupted"
		_, err = tx.ExecContext(ctx, `INSERT INTO deployment_receipts (
			id, run_id, environment, adapter, status, base_sha, head_sha, tested_tree_sha,
			artifact_digest, merge_sha, deployed_sha, verified, payload, created_at, verified_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			recoveryID, open.receipt.RunID, open.receipt.Environment, open.receipt.Adapter,
			string(DeploymentStatusInterrupted), open.receipt.BaseSHA, open.receipt.HeadSHA,
			open.receipt.TestedTreeSHA, open.receipt.ArtifactDigest, open.receipt.MergeSHA,
			open.receipt.DeployedSHA, false, string(payload), formatTime(now), nil)
		if err != nil {
			return classifyWriteError("append interrupted deployment recovery", err)
		}
	}
	return nil
}

func deploymentAttemptID(receipt DeploymentReceipt) string {
	var payload struct {
		AttemptID string `json:"attemptId"`
	}
	if json.Unmarshal(receipt.Payload, &payload) == nil && strings.TrimSpace(payload.AttemptID) != "" {
		return strings.TrimSpace(payload.AttemptID)
	}
	return receipt.ID
}

func deploymentAttemptKey(receipt DeploymentReceipt, attempt string) string {
	return receipt.Environment + "\x00" + receipt.Adapter + "\x00" + attempt
}

// ReconcileActiveRuns is an alias with scheduler-oriented naming.
func (s *Store) ReconcileActiveRuns(ctx context.Context, reason string) (int64, error) {
	return s.ReconcileAfterCrash(ctx, reason)
}
