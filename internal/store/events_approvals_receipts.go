package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// AppendEvent appends an immutable event and returns its assigned sequence ID.
func (s *Store) AppendEvent(ctx context.Context, event Event) (Event, error) {
	if strings.TrimSpace(event.Type) == "" {
		return Event{}, fmt.Errorf("%w: event type is required", ErrInvalid)
	}
	payload, err := normalizeJSON(event.Payload)
	if err != nil {
		return Event{}, err
	}
	event.Payload = payload
	event.CreatedAt = normalizeTime(event.CreatedAt, s.clock())

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, fmt.Errorf("begin append event: %w", err)
	}
	defer rollback(tx)

	if event.RunID != "" {
		run, err := getRun(ctx, tx, event.RunID)
		if err != nil {
			return Event{}, err
		}
		if event.ProjectID == "" {
			event.ProjectID = run.ProjectID
		} else if event.ProjectID != run.ProjectID {
			return Event{}, fmt.Errorf("%w: event project %q does not own run %q", ErrInvalid, event.ProjectID, event.RunID)
		}
	} else if event.ProjectID != "" {
		if _, err := getProjectTx(ctx, tx, event.ProjectID); err != nil {
			return Event{}, err
		}
	}

	result, err := tx.ExecContext(ctx, `INSERT INTO events(project_id, run_id, type, payload, created_at)
		VALUES (?, ?, ?, ?, ?)`, nullableString(event.ProjectID), nullableString(event.RunID),
		event.Type, string(event.Payload), formatTime(event.CreatedAt))
	if err != nil {
		return Event{}, classifyWriteError("append event", err)
	}
	event.ID, err = result.LastInsertId()
	if err != nil {
		return Event{}, fmt.Errorf("read event id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Event{}, fmt.Errorf("commit append event: %w", err)
	}
	return event, nil
}

// ListEvents returns events in append order. Supplying afterID returns only
// events with a greater ID. An empty run ID lists events across all runs.
func (s *Store) ListEvents(ctx context.Context, runID string, afterID ...int64) ([]Event, error) {
	if len(afterID) > 1 {
		return nil, fmt.Errorf("%w: ListEvents accepts at most one after id", ErrInvalid)
	}
	query := `SELECT id, project_id, run_id, type, payload, created_at FROM events WHERE 1 = 1`
	args := make([]any, 0, 2)
	if runID != "" {
		query += " AND run_id = ?"
		args = append(args, runID)
	}
	if len(afterID) == 1 {
		query += " AND id > ?"
		args = append(args, afterID[0])
	}
	query += " ORDER BY id"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()
	events := make([]Event, 0)
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	return events, nil
}

func scanEvent(row rowScanner) (Event, error) {
	var event Event
	var projectID, runID sql.NullString
	var payload, createdAt string
	if err := row.Scan(&event.ID, &projectID, &runID, &event.Type, &payload, &createdAt); err != nil {
		return Event{}, err
	}
	if projectID.Valid {
		event.ProjectID = projectID.String
	}
	if runID.Valid {
		event.RunID = runID.String
	}
	event.Payload = json.RawMessage(payload)
	var err error
	event.CreatedAt, err = parseTime(createdAt)
	return event, err
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func getProjectTx(ctx context.Context, tx *sql.Tx, id string) (Project, error) {
	project, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id = ?", id))
	if err != nil {
		if err == sql.ErrNoRows {
			return Project{}, fmt.Errorf("%w: project %q", ErrNotFound, id)
		}
		return Project{}, fmt.Errorf("get project %q: %w", id, err)
	}
	return project, nil
}

const approvalColumns = `id, run_id, step_id, environment, status, requested_at,
	resolved_at, resolved_by, comment, payload`

// CreateApproval creates a pending approval request.
func (s *Store) CreateApproval(ctx context.Context, approval Approval) (Approval, error) {
	if strings.TrimSpace(approval.ID) == "" || strings.TrimSpace(approval.RunID) == "" {
		return Approval{}, fmt.Errorf("%w: approval id and run id are required", ErrInvalid)
	}
	if approval.Status == "" {
		approval.Status = ApprovalStatusPending
	}
	if approval.Status != ApprovalStatusPending {
		return Approval{}, fmt.Errorf("%w: new approvals must be pending", ErrInvalid)
	}
	payload, err := normalizeJSON(approval.Payload)
	if err != nil {
		return Approval{}, err
	}
	approval.Payload = payload
	approval.RequestedAt = normalizeTime(approval.RequestedAt, s.clock())
	approval.ResolvedAt = nil
	approval.ResolvedBy = ""

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("begin create approval: %w", err)
	}
	defer rollback(tx)
	if _, err := getRun(ctx, tx, approval.RunID); err != nil {
		return Approval{}, err
	}
	if approval.StepID != "" {
		if _, err := getStep(ctx, tx, approval.RunID, approval.StepID); err != nil {
			return Approval{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO approvals (
		id, run_id, step_id, environment, status, requested_at, resolved_at,
		resolved_by, comment, payload
	) VALUES (?, ?, ?, ?, ?, ?, NULL, '', ?, ?)`,
		approval.ID, approval.RunID, approval.StepID, approval.Environment,
		string(approval.Status), formatTime(approval.RequestedAt), approval.Comment,
		string(approval.Payload))
	if err != nil {
		return Approval{}, classifyWriteError("create approval", err)
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("commit create approval: %w", err)
	}
	return approval, nil
}

// GetApproval returns one approval by ID.
func (s *Store) GetApproval(ctx context.Context, id string) (Approval, error) {
	return getApproval(ctx, s.db, id)
}

func getApproval(ctx context.Context, q queryRower, id string) (Approval, error) {
	approval, err := scanApproval(q.QueryRowContext(ctx,
		"SELECT "+approvalColumns+" FROM approvals WHERE id = ?", id))
	if err != nil {
		if err == sql.ErrNoRows {
			return Approval{}, fmt.Errorf("%w: approval %q", ErrNotFound, id)
		}
		return Approval{}, fmt.Errorf("get approval %q: %w", id, err)
	}
	return approval, nil
}

// ListApprovals returns approvals for a run in request order.
func (s *Store) ListApprovals(ctx context.Context, runID string) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+approvalColumns+" FROM approvals WHERE run_id = ? ORDER BY requested_at, id", runID)
	if err != nil {
		return nil, fmt.Errorf("list approvals for run %q: %w", runID, err)
	}
	defer rows.Close()
	approvals := make([]Approval, 0)
	for rows.Next() {
		approval, err := scanApproval(rows)
		if err != nil {
			return nil, fmt.Errorf("scan approval: %w", err)
		}
		approvals = append(approvals, approval)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	return approvals, nil
}

// ListPendingApprovals returns all unresolved operator decisions in request
// order. It powers the desktop attention queue across projects.
func (s *Store) ListPendingApprovals(ctx context.Context) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+approvalColumns+" FROM approvals WHERE status = ? ORDER BY requested_at, id",
		string(ApprovalStatusPending))
	if err != nil {
		return nil, fmt.Errorf("list pending approvals: %w", err)
	}
	defer rows.Close()
	approvals := make([]Approval, 0)
	for rows.Next() {
		approval, err := scanApproval(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pending approval: %w", err)
		}
		approvals = append(approvals, approval)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending approvals: %w", err)
	}
	return approvals, nil
}

// ResolveApproval resolves a pending approval exactly once.
func (s *Store) ResolveApproval(ctx context.Context, id string, resolution ApprovalResolution) (Approval, error) {
	if !validApprovalStatus(resolution.Status) || resolution.Status == ApprovalStatusPending {
		return Approval{}, fmt.Errorf("%w: approval resolution must be approved, rejected, or cancelled", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("begin resolve approval: %w", err)
	}
	defer rollback(tx)
	approval, err := getApproval(ctx, tx, id)
	if err != nil {
		return Approval{}, err
	}
	if approval.Status != ApprovalStatusPending {
		return Approval{}, fmt.Errorf("%w: approval %q is already %q", ErrConflict, id, approval.Status)
	}
	if resolution.Payload != nil {
		approval.Payload, err = normalizeJSON(resolution.Payload)
		if err != nil {
			return Approval{}, err
		}
	}
	now := s.clock()
	approval.Status = resolution.Status
	approval.ResolvedAt = &now
	approval.ResolvedBy = resolution.ResolvedBy
	approval.Comment = resolution.Comment
	result, err := tx.ExecContext(ctx, `UPDATE approvals SET
		status = ?, resolved_at = ?, resolved_by = ?, comment = ?, payload = ?
		WHERE id = ? AND status = ?`, string(approval.Status), formatTime(now),
		approval.ResolvedBy, approval.Comment, string(approval.Payload), approval.ID,
		string(ApprovalStatusPending))
	if err != nil {
		return Approval{}, classifyWriteError("resolve approval", err)
	}
	if err := requireOneRow(result, "approval", approval.ID); err != nil {
		return Approval{}, fmt.Errorf("%w: approval %q was resolved concurrently", ErrConflict, approval.ID)
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("commit resolve approval: %w", err)
	}
	return approval, nil
}

func scanApproval(row rowScanner) (Approval, error) {
	var approval Approval
	var status, requestedAt, payload string
	var resolvedAt sql.NullString
	if err := row.Scan(&approval.ID, &approval.RunID, &approval.StepID, &approval.Environment,
		&status, &requestedAt, &resolvedAt, &approval.ResolvedBy, &approval.Comment, &payload); err != nil {
		return Approval{}, err
	}
	approval.Status = ApprovalStatus(status)
	approval.Payload = json.RawMessage(payload)
	var err error
	if approval.RequestedAt, err = parseTime(requestedAt); err != nil {
		return Approval{}, err
	}
	if approval.ResolvedAt, err = parseOptionalTime(resolvedAt); err != nil {
		return Approval{}, err
	}
	return approval, nil
}

const receiptColumns = `id, run_id, environment, adapter, status, base_sha, head_sha,
	tested_tree_sha, artifact_digest, merge_sha, deployed_sha, verified, payload,
	created_at, verified_at`

// CreateDeploymentReceipt stores immutable deployment evidence. Missing lineage
// values are copied from the run; contradictory values are rejected.
func (s *Store) CreateDeploymentReceipt(ctx context.Context, receipt DeploymentReceipt) (DeploymentReceipt, error) {
	if strings.TrimSpace(receipt.ID) == "" || strings.TrimSpace(receipt.RunID) == "" ||
		strings.TrimSpace(receipt.Environment) == "" || strings.TrimSpace(receipt.Adapter) == "" {
		return DeploymentReceipt{}, fmt.Errorf("%w: receipt id, run id, environment, and adapter are required", ErrInvalid)
	}
	if receipt.Status == "" {
		receipt.Status = DeploymentStatusStarted
	}
	if !validDeploymentStatus(receipt.Status) {
		return DeploymentReceipt{}, fmt.Errorf("%w: unknown deployment status %q", ErrInvalid, receipt.Status)
	}
	if receipt.Status == DeploymentStatusSucceeded && receipt.DeployedSHA == "" {
		return DeploymentReceipt{}, fmt.Errorf("%w: a successful receipt requires deployed sha", ErrInvalid)
	}
	if receipt.Verified && receipt.Status != DeploymentStatusSucceeded {
		return DeploymentReceipt{}, fmt.Errorf("%w: only a successful deployment can be verified", ErrInvalid)
	}
	payload, err := normalizeJSON(receipt.Payload)
	if err != nil {
		return DeploymentReceipt{}, err
	}
	receipt.Payload = payload
	receipt.CreatedAt = normalizeTime(receipt.CreatedAt, s.clock())
	receipt.VerifiedAt = normalizeOptionalTime(receipt.VerifiedAt)
	if receipt.Verified && receipt.VerifiedAt == nil {
		t := receipt.CreatedAt
		receipt.VerifiedAt = &t
	}
	if !receipt.Verified && receipt.VerifiedAt != nil {
		return DeploymentReceipt{}, fmt.Errorf("%w: unverified receipt cannot have verified_at", ErrInvalid)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DeploymentReceipt{}, fmt.Errorf("begin create deployment receipt: %w", err)
	}
	defer rollback(tx)
	run, err := getRun(ctx, tx, receipt.RunID)
	if err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.BaseSHA, err = reconcileLineage("base sha", receipt.BaseSHA, run.BaseSHA); err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.HeadSHA, err = reconcileLineage("head sha", receipt.HeadSHA, run.HeadSHA); err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.TestedTreeSHA, err = reconcileLineage("tested tree sha", receipt.TestedTreeSHA, run.TestedTreeSHA); err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.ArtifactDigest, err = reconcileLineage("artifact digest", receipt.ArtifactDigest, run.ArtifactDigest); err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.MergeSHA, err = reconcileLineage("merge sha", receipt.MergeSHA, run.MergeSHA); err != nil {
		return DeploymentReceipt{}, err
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO deployment_receipts (
		id, run_id, environment, adapter, status, base_sha, head_sha, tested_tree_sha,
		artifact_digest, merge_sha, deployed_sha, verified, payload, created_at, verified_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.ID, receipt.RunID, receipt.Environment, receipt.Adapter, string(receipt.Status),
		receipt.BaseSHA, receipt.HeadSHA, receipt.TestedTreeSHA, receipt.ArtifactDigest,
		receipt.MergeSHA, receipt.DeployedSHA, receipt.Verified, string(receipt.Payload),
		formatTime(receipt.CreatedAt), formatOptionalTime(receipt.VerifiedAt))
	if err != nil {
		return DeploymentReceipt{}, classifyWriteError("create deployment receipt", err)
	}
	if err := tx.Commit(); err != nil {
		return DeploymentReceipt{}, fmt.Errorf("commit create deployment receipt: %w", err)
	}
	return receipt, nil
}

func reconcileLineage(name, receiptValue, runValue string) (string, error) {
	if receiptValue == "" {
		return runValue, nil
	}
	if runValue != "" && receiptValue != runValue {
		return "", fmt.Errorf("%w: receipt %s does not match run", ErrConflict, name)
	}
	return receiptValue, nil
}

// GetDeploymentReceipt returns one receipt by ID.
func (s *Store) GetDeploymentReceipt(ctx context.Context, id string) (DeploymentReceipt, error) {
	receipt, err := scanReceipt(s.db.QueryRowContext(ctx,
		"SELECT "+receiptColumns+" FROM deployment_receipts WHERE id = ?", id))
	if err != nil {
		if err == sql.ErrNoRows {
			return DeploymentReceipt{}, fmt.Errorf("%w: deployment receipt %q", ErrNotFound, id)
		}
		return DeploymentReceipt{}, fmt.Errorf("get deployment receipt %q: %w", id, err)
	}
	return receipt, nil
}

// ListDeploymentReceipts returns receipts for a run in creation order.
func (s *Store) ListDeploymentReceipts(ctx context.Context, runID string) ([]DeploymentReceipt, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+receiptColumns+" FROM deployment_receipts WHERE run_id = ? ORDER BY created_at, id", runID)
	if err != nil {
		return nil, fmt.Errorf("list deployment receipts: %w", err)
	}
	defer rows.Close()
	receipts := make([]DeploymentReceipt, 0)
	for rows.Next() {
		receipt, err := scanReceipt(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deployment receipt: %w", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list deployment receipts: %w", err)
	}
	return receipts, nil
}

func scanReceipt(row rowScanner) (DeploymentReceipt, error) {
	var receipt DeploymentReceipt
	var status, payload, createdAt string
	var verified int
	var verifiedAt sql.NullString
	if err := row.Scan(&receipt.ID, &receipt.RunID, &receipt.Environment, &receipt.Adapter,
		&status, &receipt.BaseSHA, &receipt.HeadSHA, &receipt.TestedTreeSHA,
		&receipt.ArtifactDigest, &receipt.MergeSHA, &receipt.DeployedSHA, &verified,
		&payload, &createdAt, &verifiedAt); err != nil {
		return DeploymentReceipt{}, err
	}
	receipt.Status = DeploymentStatus(status)
	receipt.Verified = verified != 0
	receipt.Payload = json.RawMessage(payload)
	var err error
	if receipt.CreatedAt, err = parseTime(createdAt); err != nil {
		return DeploymentReceipt{}, err
	}
	if receipt.VerifiedAt, err = parseOptionalTime(verifiedAt); err != nil {
		return DeploymentReceipt{}, err
	}
	return receipt, nil
}
