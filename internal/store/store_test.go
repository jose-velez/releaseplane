package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2026, time.July, 9, 16, 30, 12, 345_000_000, time.UTC)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "releaseplane.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	store.now = func() time.Time { return testNow }
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return store
}

func createTestProject(t *testing.T, store *Store, id string) Project {
	t.Helper()
	project, err := store.CreateProject(context.Background(), Project{
		ID:             id,
		Name:           "Project " + id,
		RepositoryPath: "/tmp/" + id,
		Payload:        json.RawMessage(`{"resourceWeight":2}`),
	})
	if err != nil {
		t.Fatalf("CreateProject() error = %v", err)
	}
	return project
}

func TestProjectCRUDMigrationAndPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "releaseplane.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return testNow }

	local := time.FixedZone("test-west", -7*60*60)
	created := testNow.In(local)
	project, err := store.CreateProject(ctx, Project{
		ID:             "alpha",
		Name:           "Alpha",
		RepositoryPath: "/work/alpha",
		ManifestPath:   "/work/alpha/.releaseplane.yml",
		DefaultBranch:  "trunk",
		Forge:          "github",
		Payload:        json.RawMessage(`{"private":true}`),
		CreatedAt:      created,
	})
	if err != nil {
		t.Fatalf("CreateProject() error = %v", err)
	}
	if project.CreatedAt.Location() != time.UTC || !project.CreatedAt.Equal(testNow) {
		t.Fatalf("CreatedAt = %v, want UTC %v", project.CreatedAt, testNow)
	}
	if project.UpdatedAt.Location() != time.UTC {
		t.Fatalf("UpdatedAt location = %v, want UTC", project.UpdatedAt.Location())
	}

	if _, err := store.CreateProject(ctx, Project{
		ID: "alpha", Name: "Duplicate", RepositoryPath: "/tmp/duplicate",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate CreateProject() error = %v, want ErrConflict", err)
	}
	if _, err := store.CreateProject(ctx, Project{
		ID: "bad", Name: "Bad", RepositoryPath: "/tmp/bad", Payload: json.RawMessage(`{`),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid JSON CreateProject() error = %v, want ErrInvalid", err)
	}

	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("ListProjects() = %v, %v; want one project", projects, err)
	}
	var rawTimestamp string
	if err := store.db.QueryRowContext(ctx, "SELECT created_at FROM projects WHERE id = 'alpha'").Scan(&rawTimestamp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(rawTimestamp, "Z") {
		t.Fatalf("stored timestamp %q is not UTC RFC3339", rawTimestamp)
	}
	if _, err := time.Parse(time.RFC3339Nano, rawTimestamp); err != nil {
		t.Fatalf("stored timestamp %q is not RFC3339: %v", rawTimestamp, err)
	}
	var version int
	if err := store.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("schema version = %d, want 2", version)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen error = %v", err)
	}
	defer reopened.Close()
	got, err := reopened.GetProject(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Alpha" || got.DefaultBranch != "trunk" || string(got.Payload) != `{"private":true}` {
		t.Fatalf("reopened project = %#v", got)
	}
	if _, err := reopened.GetProject(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProject(missing) error = %v, want ErrNotFound", err)
	}
}

func TestCreateRunIsAtomic(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")

	_, err := store.CreateRun(ctx, Run{ID: "duplicate-steps", ProjectID: "alpha"},
		Step{ID: "test", Name: "Test", Required: true},
		Step{ID: "test", Name: "Test again", Required: true},
	)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateRun() error = %v, want ErrConflict", err)
	}
	if _, err := store.GetRun(ctx, "duplicate-steps"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partially-created run remained after rollback: %v", err)
	}

	if _, err := store.CreateRun(ctx, Run{ID: "orphan", ProjectID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("orphan CreateRun() error = %v, want ErrNotFound", err)
	}
}

func TestRunAndStepUpdatesAreTransactional(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")
	run, err := store.CreateRun(ctx, Run{
		ID:        "run-1",
		ProjectID: "alpha",
		Trigger:   "manual",
		BaseSHA:   "base",
		HeadSHA:   "head",
		Payload:   json.RawMessage(`{"mode":"ship"}`),
	},
		Step{ID: "review", Name: "Review", Required: true},
		Step{ID: "test", Name: "Test", Required: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != RunStatusQueued || run.StartedAt != nil || run.FinishedAt != nil {
		t.Fatalf("new run state = %#v", run)
	}
	steps, err := store.ListSteps(ctx, run.ID)
	if err != nil || len(steps) != 2 || steps[0].Position != 0 || steps[1].Position != 1 {
		t.Fatalf("ListSteps() = %#v, %v", steps, err)
	}

	testingStatus := RunStatusTesting
	runningStatus := StepStatusRunning
	run, updated, err := store.UpdateRunAndSteps(ctx, run.ID,
		RunUpdate{Status: &testingStatus},
		StepUpdate{ID: "review", Status: &runningStatus, Attempt: ptr(1)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != RunStatusTesting || run.StartedAt == nil || len(updated) != 1 || updated[0].StartedAt == nil {
		t.Fatalf("active update = run %#v, steps %#v", run, updated)
	}

	verifying := RunStatusVerifying
	succeededStep := StepStatusSucceeded
	_, _, err = store.UpdateRunAndSteps(ctx, run.ID,
		RunUpdate{Status: &verifying},
		StepUpdate{ID: "review", Status: &succeededStep},
		StepUpdate{ID: "missing", Status: &succeededStep},
	)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("atomic update error = %v, want ErrNotFound", err)
	}
	runAfterRollback, err := store.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	reviewAfterRollback, err := store.GetStep(ctx, run.ID, "review")
	if err != nil {
		t.Fatal(err)
	}
	if runAfterRollback.Status != RunStatusTesting || reviewAfterRollback.Status != StepStatusRunning {
		t.Fatalf("transaction did not roll back: run=%q step=%q", runAfterRollback.Status, reviewAfterRollback.Status)
	}

	succeededRun := RunStatusSucceeded
	if _, err := store.UpdateRun(ctx, run.ID, RunUpdate{Status: &succeededRun}); !errors.Is(err, ErrConflict) {
		t.Fatalf("premature success error = %v, want ErrConflict", err)
	}
	run, updated, err = store.UpdateRunAndSteps(ctx, run.ID,
		RunUpdate{
			Status:         &succeededRun,
			TestedTreeSHA:  ptr("tree"),
			ArtifactDigest: ptr("sha256:artifact"),
			MergeSHA:       ptr("merge"),
		},
		StepUpdate{ID: "review", Status: &succeededStep},
		StepUpdate{ID: "test", Status: &succeededStep},
	)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != RunStatusSucceeded || run.FinishedAt == nil || len(updated) != 2 {
		t.Fatalf("successful update = run %#v, steps %#v", run, updated)
	}
	failed := RunStatusFailed
	if _, err := store.UpdateRun(ctx, run.ID, RunUpdate{Status: &failed}); !errors.Is(err, ErrConflict) {
		t.Fatalf("terminal transition error = %v, want ErrConflict", err)
	}

	runs, err := store.ListRuns(ctx, "alpha")
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("ListRuns() = %#v, %v", runs, err)
	}
}

func TestEventsAreOrderedFilterableAndConcurrent(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")
	if _, err := store.CreateRun(ctx, Run{ID: "run-events", ProjectID: "alpha"}); err != nil {
		t.Fatal(err)
	}

	first, err := store.AppendEvent(ctx, Event{
		RunID: "run-events", Type: "run.created", Payload: json.RawMessage(`{"sequence":0}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.ProjectID != "alpha" || first.ID == 0 {
		t.Fatalf("AppendEvent() = %#v", first)
	}
	if _, err := store.AppendEvent(ctx, Event{
		ProjectID: "wrong", RunID: "run-events", Type: "bad",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched event error = %v, want ErrInvalid", err)
	}
	if _, err := store.AppendEvent(ctx, Event{Type: "bad-json", Payload: json.RawMessage(`[`)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid event JSON error = %v, want ErrInvalid", err)
	}

	const concurrentEvents = 20
	var wg sync.WaitGroup
	errs := make(chan error, concurrentEvents)
	for i := 0; i < concurrentEvents; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := store.AppendEvent(ctx, Event{
				RunID:   "run-events",
				Type:    "step.output",
				Payload: json.RawMessage(fmt.Sprintf(`{"sequence":%d}`, i+1)),
			})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent AppendEvent() error = %v", err)
		}
	}

	events, err := store.ListEvents(ctx, "run-events")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != concurrentEvents+1 {
		t.Fatalf("event count = %d, want %d", len(events), concurrentEvents+1)
	}
	ids := make([]int64, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	if !sort.SliceIsSorted(ids, func(i, j int) bool { return ids[i] < ids[j] }) {
		t.Fatalf("event IDs are not ordered: %v", ids)
	}
	after, err := store.ListEvents(ctx, "run-events", events[len(events)-2].ID)
	if err != nil || len(after) != 1 || after[0].ID != events[len(events)-1].ID {
		t.Fatalf("ListEvents(after) = %#v, %v", after, err)
	}
}

func TestApprovalResolutionIsDurableAndSingleUse(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")
	if _, err := store.CreateRun(ctx, Run{ID: "run-approval", ProjectID: "alpha"},
		Step{ID: "deploy", Name: "Deploy", Required: true}); err != nil {
		t.Fatal(err)
	}
	approval, err := store.CreateApproval(ctx, Approval{
		ID: "approval-1", RunID: "run-approval", StepID: "deploy", Environment: "production",
		Payload: json.RawMessage(`{"requestedBy":"policy"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if approval.Status != ApprovalStatusPending || approval.ResolvedAt != nil {
		t.Fatalf("new approval = %#v", approval)
	}
	approval, err = store.ResolveApproval(ctx, approval.ID, ApprovalResolution{
		Status: ApprovalStatusApproved, ResolvedBy: "jose", Comment: "ship it",
		Payload: json.RawMessage(`{"confirmedHead":"abc"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if approval.Status != ApprovalStatusApproved || approval.ResolvedAt == nil || approval.ResolvedBy != "jose" {
		t.Fatalf("resolved approval = %#v", approval)
	}
	if _, err := store.ResolveApproval(ctx, approval.ID, ApprovalResolution{
		Status: ApprovalStatusRejected,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second ResolveApproval() error = %v, want ErrConflict", err)
	}
	got, err := store.GetApproval(ctx, approval.ID)
	if err != nil || got.Status != ApprovalStatusApproved || string(got.Payload) != `{"confirmedHead":"abc"}` {
		t.Fatalf("GetApproval() = %#v, %v", got, err)
	}
	listed, err := store.ListApprovals(ctx, "run-approval")
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListApprovals() = %#v, %v", listed, err)
	}
}

func TestDeploymentReceiptPreservesExactLineage(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")
	if _, err := store.CreateRun(ctx, Run{
		ID:             "run-deploy",
		ProjectID:      "alpha",
		Status:         RunStatusSucceeded,
		BaseSHA:        "base",
		HeadSHA:        "head",
		TestedTreeSHA:  "tree",
		ArtifactDigest: "sha256:artifact",
		MergeSHA:       "merge",
	}); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.CreateDeploymentReceipt(ctx, DeploymentReceipt{
		ID:          "receipt-1",
		RunID:       "run-deploy",
		Environment: "production",
		Adapter:     "ssh-systemd",
		Status:      DeploymentStatusSucceeded,
		DeployedSHA: "merge",
		Verified:    true,
		Payload:     json.RawMessage(`{"health":"ok"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.BaseSHA != "base" || receipt.HeadSHA != "head" ||
		receipt.TestedTreeSHA != "tree" || receipt.ArtifactDigest != "sha256:artifact" ||
		receipt.MergeSHA != "merge" || receipt.VerifiedAt == nil {
		t.Fatalf("receipt lineage = %#v", receipt)
	}
	if _, err := store.CreateDeploymentReceipt(ctx, DeploymentReceipt{
		ID: "receipt-bad", RunID: "run-deploy", Environment: "production", Adapter: "ssh-systemd",
		Status: DeploymentStatusSucceeded, MergeSHA: "different", DeployedSHA: "different",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched lineage error = %v, want ErrConflict", err)
	}
	if _, err := store.CreateDeploymentReceipt(ctx, DeploymentReceipt{
		ID: "receipt-no-sha", RunID: "run-deploy", Environment: "production", Adapter: "ssh-systemd",
		Status: DeploymentStatusSucceeded,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("success without deployed sha error = %v, want ErrInvalid", err)
	}
	got, err := store.GetDeploymentReceipt(ctx, receipt.ID)
	if err != nil || !got.Verified || got.DeployedSHA != "merge" {
		t.Fatalf("GetDeploymentReceipt() = %#v, %v", got, err)
	}
	listed, err := store.ListDeploymentReceipts(ctx, "run-deploy")
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListDeploymentReceipts() = %#v, %v", listed, err)
	}
}

func TestCrashReconciliationInterruptsOnlyActiveRuns(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")

	active := []struct {
		id     string
		status RunStatus
	}{
		{"reviewing", RunStatusReviewing},
		{"waiting", RunStatusAwaitingApproval},
		{"deploying", RunStatusDeploying},
	}
	for _, item := range active {
		if _, err := store.CreateRun(ctx, Run{ID: item.id, ProjectID: "alpha", Status: item.status},
			Step{ID: "work", Name: "Work", Status: StepStatusRunning, Required: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.CreateApproval(ctx, Approval{
		ID: "pending", RunID: "waiting", StepID: "work", Status: ApprovalStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRun(ctx, Run{ID: "queued", ProjectID: "alpha", Status: RunStatusQueued},
		Step{ID: "work", Name: "Work", Status: StepStatusQueued, Required: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRun(ctx, Run{ID: "successful", ProjectID: "alpha", Status: RunStatusSucceeded},
		Step{ID: "work", Name: "Work", Status: StepStatusSucceeded, Required: true}); err != nil {
		t.Fatal(err)
	}

	count, err := store.ReconcileAfterCrash(ctx, "test restart")
	if err != nil {
		t.Fatal(err)
	}
	if count != int64(len(active)) {
		t.Fatalf("ReconcileAfterCrash() count = %d, want %d", count, len(active))
	}
	for _, item := range active {
		run, err := store.GetRun(ctx, item.id)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != RunStatusInterrupted || run.FinishedAt == nil || !strings.Contains(run.ErrorMessage, "test restart") {
			t.Fatalf("reconciled run %q = %#v", item.id, run)
		}
		step, err := store.GetStep(ctx, item.id, "work")
		if err != nil || step.Status != StepStatusInterrupted || step.FinishedAt == nil {
			t.Fatalf("reconciled step %q = %#v, %v", item.id, step, err)
		}
		events, err := store.ListEvents(ctx, item.id)
		if err != nil || len(events) != 1 || events[0].Type != "run.interrupted" {
			t.Fatalf("interruption events for %q = %#v, %v", item.id, events, err)
		}
		var payload map[string]string
		if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload["previousStatus"] != string(item.status) || payload["reason"] != "test restart" {
			t.Fatalf("interruption payload for %q = %#v", item.id, payload)
		}
	}
	queued, err := store.GetRun(ctx, "queued")
	if err != nil || queued.Status != RunStatusQueued || queued.FinishedAt != nil {
		t.Fatalf("queued run changed = %#v, %v", queued, err)
	}
	successful, err := store.GetRun(ctx, "successful")
	if err != nil || successful.Status != RunStatusSucceeded {
		t.Fatalf("successful run changed = %#v, %v", successful, err)
	}
	approval, err := store.GetApproval(ctx, "pending")
	if err != nil || approval.Status != ApprovalStatusCancelled || approval.ResolvedAt == nil {
		t.Fatalf("stale approval = %#v, %v", approval, err)
	}
	count, err = store.ReconcileAfterCrash(ctx, "second restart")
	if err != nil || count != 0 {
		t.Fatalf("idempotent ReconcileAfterCrash() = %d, %v", count, err)
	}
}

func TestListQueuedRunsReturnsOldestFirst(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")

	items := []Run{
		{ID: "newer", ProjectID: "alpha", Status: RunStatusQueued, CreatedAt: testNow.Add(time.Minute)},
		{ID: "older-b", ProjectID: "alpha", Status: RunStatusQueued, CreatedAt: testNow.Add(-time.Minute)},
		{ID: "older-a", ProjectID: "alpha", Status: RunStatusQueued, CreatedAt: testNow.Add(-time.Minute)},
		{ID: "active", ProjectID: "alpha", Status: RunStatusTesting, CreatedAt: testNow.Add(-time.Hour)},
	}
	for _, run := range items {
		if _, err := store.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := store.ListQueuedRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"older-a", "older-b", "newer"}
	if len(queued) != len(want) {
		t.Fatalf("ListQueuedRuns() = %#v", queued)
	}
	for index, run := range queued {
		if run.ID != want[index] {
			t.Errorf("ListQueuedRuns()[%d].ID = %q, want %q", index, run.ID, want[index])
		}
	}
}

func TestCrashReconciliationAppendsInterruptedReceiptForOpenDeploymentAttempt(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestProject(t, store, "alpha")
	lineage := Run{
		ID: "deploy-crash", ProjectID: "alpha", Status: RunStatusDeploying,
		BaseSHA: "base", HeadSHA: "head", TestedTreeSHA: "tree",
		ArtifactDigest: "source-tree:tree", MergeSHA: "merge",
	}
	if _, err := store.CreateRun(ctx, lineage,
		Step{ID: "deploy:production", Name: "Deploy", Status: StepStatusRunning, Required: true}); err != nil {
		t.Fatal(err)
	}
	createReceipt := func(receipt DeploymentReceipt) {
		t.Helper()
		if _, err := store.CreateDeploymentReceipt(ctx, receipt); err != nil {
			t.Fatal(err)
		}
	}
	createReceipt(DeploymentReceipt{
		ID: "open-started", RunID: lineage.ID, Environment: "production", Adapter: "ssh-systemd",
		Status: DeploymentStatusStarted, Payload: json.RawMessage(`{"attemptId":"attempt-open"}`),
	})
	createReceipt(DeploymentReceipt{
		ID: "closed-started", RunID: lineage.ID, Environment: "production", Adapter: "ssh-systemd",
		Status: DeploymentStatusStarted, Payload: json.RawMessage(`{"attemptId":"attempt-closed"}`),
	})
	createReceipt(DeploymentReceipt{
		ID: "closed-failed", RunID: lineage.ID, Environment: "production", Adapter: "ssh-systemd",
		Status: DeploymentStatusFailed, Payload: json.RawMessage(`{"attemptId":"attempt-closed","reason":"remote failure"}`),
	})

	count, err := store.ReconcileAfterCrash(ctx, "daemon restarted during deployment")
	if err != nil || count != 1 {
		t.Fatalf("ReconcileAfterCrash() = %d, %v", count, err)
	}
	receipts, err := store.ListDeploymentReceipts(ctx, lineage.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 4 {
		t.Fatalf("receipts = %#v, want one append-only recovery", receipts)
	}
	recovery, err := store.GetDeploymentReceipt(ctx, "open-started_recovery_interrupted")
	if err != nil {
		t.Fatal(err)
	}
	if recovery.Status != DeploymentStatusInterrupted || recovery.Verified || recovery.VerifiedAt != nil {
		t.Fatalf("recovery status = %#v", recovery)
	}
	if recovery.BaseSHA != lineage.BaseSHA || recovery.HeadSHA != lineage.HeadSHA ||
		recovery.TestedTreeSHA != lineage.TestedTreeSHA || recovery.ArtifactDigest != lineage.ArtifactDigest ||
		recovery.MergeSHA != lineage.MergeSHA {
		t.Fatalf("recovery lineage = %#v, want %#v", recovery, lineage)
	}
	var payload map[string]string
	if err := json.Unmarshal(recovery.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["attemptId"] != "attempt-open" || payload["reason"] != "daemon restarted during deployment" ||
		payload["startedReceiptId"] != "open-started" || payload["source"] != "releaseplane/recovery" {
		t.Fatalf("recovery payload = %#v", payload)
	}
	original, err := store.GetDeploymentReceipt(ctx, "open-started")
	if err != nil || original.Status != DeploymentStatusStarted {
		t.Fatalf("original receipt was mutated: %#v, %v", original, err)
	}
	count, err = store.ReconcileAfterCrash(ctx, "second restart")
	if err != nil || count != 0 {
		t.Fatalf("second ReconcileAfterCrash() = %d, %v", count, err)
	}
	receipts, err = store.ListDeploymentReceipts(ctx, lineage.ID)
	if err != nil || len(receipts) != 4 {
		t.Fatalf("second receipt list = %#v, %v", receipts, err)
	}
}

func ptr[T any](value T) *T {
	return &value
}
