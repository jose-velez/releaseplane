package store

import (
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("store: record not found")
	// ErrConflict is returned when a uniqueness or state-transition constraint is violated.
	ErrConflict = errors.New("store: conflict")
	// ErrInvalid is returned when a record cannot be persisted safely.
	ErrInvalid = errors.New("store: invalid record")
)

// Project is a registered repository and its durable ReleasePlane configuration.
type Project struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	RepositoryPath string          `json:"repositoryPath"`
	ManifestPath   string          `json:"manifestPath,omitempty"`
	DefaultBranch  string          `json:"defaultBranch"`
	Forge          string          `json:"forge"`
	Payload        json.RawMessage `json:"payload"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

type RunStatus string

const (
	RunStatusQueued           RunStatus = "queued"
	RunStatusPreparing        RunStatus = "preparing"
	RunStatusReviewing        RunStatus = "reviewing"
	RunStatusRepairing        RunStatus = "repairing"
	RunStatusTesting          RunStatus = "testing"
	RunStatusAwaitingApproval RunStatus = "awaiting_approval"
	RunStatusMerging          RunStatus = "merging"
	RunStatusDeploying        RunStatus = "deploying"
	RunStatusVerifying        RunStatus = "verifying"
	RunStatusCancelling       RunStatus = "cancelling"
	RunStatusSucceeded        RunStatus = "succeeded"
	RunStatusFailed           RunStatus = "failed"
	RunStatusCancelled        RunStatus = "cancelled"
	RunStatusInterrupted      RunStatus = "interrupted"
)

// IsTerminal reports whether no more work should execute for the run.
func (s RunStatus) IsTerminal() bool {
	switch s {
	case RunStatusSucceeded, RunStatusFailed, RunStatusCancelled, RunStatusInterrupted:
		return true
	default:
		return false
	}
}

// IsActive reports whether a daemon was actively responsible for the run. Queued
// work is intentionally excluded because it can safely remain queued across a restart.
func (s RunStatus) IsActive() bool {
	switch s {
	case RunStatusPreparing,
		RunStatusReviewing,
		RunStatusRepairing,
		RunStatusTesting,
		RunStatusAwaitingApproval,
		RunStatusMerging,
		RunStatusDeploying,
		RunStatusVerifying,
		RunStatusCancelling:
		return true
	default:
		return false
	}
}

func validRunStatus(s RunStatus) bool {
	return s == RunStatusQueued || s.IsActive() || s.IsTerminal()
}

// Run is one durable release attempt. The lineage fields are deliberately
// explicit so a successful deployment can be tied to the exact tested tree.
type Run struct {
	ID             string          `json:"id"`
	ProjectID      string          `json:"projectId"`
	Status         RunStatus       `json:"status"`
	Trigger        string          `json:"trigger,omitempty"`
	BaseSHA        string          `json:"baseSha,omitempty"`
	HeadSHA        string          `json:"headSha,omitempty"`
	TestedTreeSHA  string          `json:"testedTreeSha,omitempty"`
	ArtifactDigest string          `json:"artifactDigest,omitempty"`
	MergeSHA       string          `json:"mergeSha,omitempty"`
	ErrorMessage   string          `json:"errorMessage,omitempty"`
	Payload        json.RawMessage `json:"payload"`
	CreatedAt      time.Time       `json:"createdAt"`
	StartedAt      *time.Time      `json:"startedAt,omitempty"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	FinishedAt     *time.Time      `json:"finishedAt,omitempty"`
}

type StepStatus string

const (
	StepStatusQueued      StepStatus = "queued"
	StepStatusRunning     StepStatus = "running"
	StepStatusSucceeded   StepStatus = "succeeded"
	StepStatusFailed      StepStatus = "failed"
	StepStatusSkipped     StepStatus = "skipped"
	StepStatusCancelled   StepStatus = "cancelled"
	StepStatusInterrupted StepStatus = "interrupted"
)

func (s StepStatus) IsTerminal() bool {
	switch s {
	case StepStatusSucceeded, StepStatusFailed, StepStatusSkipped, StepStatusCancelled, StepStatusInterrupted:
		return true
	default:
		return false
	}
}

func validStepStatus(s StepStatus) bool {
	return s == StepStatusQueued || s == StepStatusRunning || s.IsTerminal()
}

// Step is one pipeline step. IDs are unique within a run.
type Step struct {
	ID           string          `json:"id"`
	RunID        string          `json:"runId"`
	Name         string          `json:"name"`
	Position     int             `json:"position"`
	Status       StepStatus      `json:"status"`
	Attempt      int             `json:"attempt"`
	Required     bool            `json:"required"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
	Payload      json.RawMessage `json:"payload"`
	CreatedAt    time.Time       `json:"createdAt"`
	StartedAt    *time.Time      `json:"startedAt,omitempty"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	FinishedAt   *time.Time      `json:"finishedAt,omitempty"`
}

// Event is an append-only, ordered audit record. ProjectID and RunID may be
// empty for installation-wide events.
type Event struct {
	ID        int64           `json:"id"`
	ProjectID string          `json:"projectId,omitempty"`
	RunID     string          `json:"runId,omitempty"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

type ApprovalStatus string

const (
	ApprovalStatusPending   ApprovalStatus = "pending"
	ApprovalStatusApproved  ApprovalStatus = "approved"
	ApprovalStatusRejected  ApprovalStatus = "rejected"
	ApprovalStatusCancelled ApprovalStatus = "cancelled"
)

func validApprovalStatus(s ApprovalStatus) bool {
	switch s {
	case ApprovalStatusPending, ApprovalStatusApproved, ApprovalStatusRejected, ApprovalStatusCancelled:
		return true
	default:
		return false
	}
}

// Approval is a durable human authorization request associated with a run.
type Approval struct {
	ID          string          `json:"id"`
	RunID       string          `json:"runId"`
	StepID      string          `json:"stepId,omitempty"`
	Environment string          `json:"environment,omitempty"`
	Status      ApprovalStatus  `json:"status"`
	RequestedAt time.Time       `json:"requestedAt"`
	ResolvedAt  *time.Time      `json:"resolvedAt,omitempty"`
	ResolvedBy  string          `json:"resolvedBy,omitempty"`
	Comment     string          `json:"comment,omitempty"`
	Payload     json.RawMessage `json:"payload"`
}

// ApprovalResolution is accepted by ResolveApproval. Payload replaces the
// request payload when provided; a nil payload preserves the original evidence.
type ApprovalResolution struct {
	Status     ApprovalStatus
	ResolvedBy string
	Comment    string
	Payload    json.RawMessage
}

type DeploymentStatus string

const (
	DeploymentStatusStarted     DeploymentStatus = "started"
	DeploymentStatusSucceeded   DeploymentStatus = "succeeded"
	DeploymentStatusFailed      DeploymentStatus = "failed"
	DeploymentStatusInterrupted DeploymentStatus = "interrupted"
)

func validDeploymentStatus(s DeploymentStatus) bool {
	switch s {
	case DeploymentStatusStarted, DeploymentStatusSucceeded, DeploymentStatusFailed, DeploymentStatusInterrupted:
		return true
	default:
		return false
	}
}

// DeploymentReceipt preserves the complete release lineage and verification
// evidence. Verified means verification actually ran and passed; it is never
// inferred merely from a successful deployment command.
type DeploymentReceipt struct {
	ID             string           `json:"id"`
	RunID          string           `json:"runId"`
	Environment    string           `json:"environment"`
	Adapter        string           `json:"adapter"`
	Status         DeploymentStatus `json:"status"`
	BaseSHA        string           `json:"baseSha,omitempty"`
	HeadSHA        string           `json:"headSha,omitempty"`
	TestedTreeSHA  string           `json:"testedTreeSha,omitempty"`
	ArtifactDigest string           `json:"artifactDigest,omitempty"`
	MergeSHA       string           `json:"mergeSha,omitempty"`
	DeployedSHA    string           `json:"deployedSha,omitempty"`
	Verified       bool             `json:"verified"`
	Payload        json.RawMessage  `json:"payload"`
	CreatedAt      time.Time        `json:"createdAt"`
	VerifiedAt     *time.Time       `json:"verifiedAt,omitempty"`
}

// RunUpdate is a partial update. Nil fields are left unchanged. A non-nil
// Payload, including JSON null, replaces the prior payload.
type RunUpdate struct {
	Status         *RunStatus
	Trigger        *string
	BaseSHA        *string
	HeadSHA        *string
	TestedTreeSHA  *string
	ArtifactDigest *string
	MergeSHA       *string
	ErrorMessage   *string
	Payload        json.RawMessage
	StartedAt      *time.Time
	FinishedAt     *time.Time
}

// StepUpdate is a partial update. ID identifies the step when used with
// UpdateRunAndSteps.
type StepUpdate struct {
	ID           string
	Name         *string
	Position     *int
	Status       *StepStatus
	Attempt      *int
	Required     *bool
	ErrorMessage *string
	Payload      json.RawMessage
	StartedAt    *time.Time
	FinishedAt   *time.Time
}
