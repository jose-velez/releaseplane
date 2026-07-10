package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/releaseplane/releaseplane/internal/agent"
	"github.com/releaseplane/releaseplane/internal/config"
	"github.com/releaseplane/releaseplane/internal/control"
	"github.com/releaseplane/releaseplane/internal/engine"
	"github.com/releaseplane/releaseplane/internal/store"
	"github.com/releaseplane/releaseplane/internal/worktree"
)

func TestHealthAndAuthentication(t *testing.T) {
	server := fixtureAPIServer(t)
	request := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	request.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d body=%s", response.Code, response.Body.String())
	}
	var list struct {
		Projects []ProjectDTO `json:"projects"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Projects == nil {
		t.Fatal("projects must be an array")
	}
}

func TestCreateRunRejectsUnknownJSONField(t *testing.T) {
	server := fixtureAPIServer(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewBufferString(`{"projectId":"x","intent":"validate","surprise":true}`))
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
}

func TestCreateRunRejectsTrailingJSON(t *testing.T) {
	server := fixtureAPIServer(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewBufferString(`{"projectId":"x","intent":"validate"} {"second":true}`))
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
}

func TestAPIPreservesExactRunPhase(t *testing.T) {
	for _, status := range []store.RunStatus{
		store.RunStatusQueued,
		store.RunStatusReviewing,
		store.RunStatusTesting,
		store.RunStatusAwaitingApproval,
		store.RunStatusDeploying,
		store.RunStatusSucceeded,
	} {
		if got := apiRunStatus(status); got != string(status) {
			t.Fatalf("apiRunStatus(%q) = %q", status, got)
		}
	}
}

func TestRunDTOExposesReviewAndBoundedSuccessfulEvidence(t *testing.T) {
	root := t.TempDir()
	database, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	ctx := context.Background()
	if _, err := database.CreateProject(ctx, store.Project{
		ID: "project", Name: "Project", RepositoryPath: root,
		ManifestPath:  filepath.Join(root, ".releaseplane", "project.yaml"),
		DefaultBranch: "main", Forge: "local", Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	metadata, _ := json.Marshal(control.RunMetadata{
		Intent: "review", Branch: "feature", HeadSHA: "head", ManifestDigest: "digest",
		Manifest: &config.Manifest{Version: 1},
	})
	report := agent.ReviewReport{Summary: "review complete", Findings: []agent.Finding{{
		Severity: agent.SeverityHigh, Title: "Finding", Body: "Details", Confidence: 0.9, Blocking: true,
	}}}
	evidence, _ := json.Marshal(control.StepEvidence{
		Output: "successful evidence", Report: &report,
		Reports: []agent.ReviewReport{report}, RepairBranch: "releaseplane/repairs/run",
	})
	run, err := database.CreateRun(ctx, store.Run{
		ID: "run", ProjectID: "project", Status: store.RunStatusQueued, Payload: metadata,
	}, store.Step{
		RunID: "run", ID: "review", Name: "Codex review", Position: 0,
		Status: store.StepStatusSucceeded, Required: true, Payload: evidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	dto, err := (&Server{Store: database}).runDTO(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(dto.Steps) != 1 || dto.Steps[0].Review == nil {
		t.Fatalf("steps = %#v", dto.Steps)
	}
	if dto.Steps[0].Review.Summary != "review complete" || dto.Steps[0].Output != "successful evidence" {
		t.Fatalf("step evidence = %#v", dto.Steps[0])
	}
	if dto.RepairBranch != "releaseplane/repairs/run" || len(dto.Steps[0].Reviews) != 1 {
		t.Fatalf("review lineage = %#v", dto)
	}
}

func fixtureAPIServer(t *testing.T) http.Handler {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	controller := control.NewService(database, engine.NewScheduler(2), worktree.Manager{Root: filepath.Join(root, "worktrees")}, filepath.Join(root, "runs"))
	return (&Server{Store: database, Control: controller, Token: "test-token", Version: "test"}).Handler()
}
