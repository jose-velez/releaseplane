package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jose-velez/releaseplane/internal/agent"
	"github.com/jose-velez/releaseplane/internal/config"
	"github.com/jose-velez/releaseplane/internal/control"
	"github.com/jose-velez/releaseplane/internal/engine"
	"github.com/jose-velez/releaseplane/internal/store"
	"github.com/jose-velez/releaseplane/internal/worktree"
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

func TestProjectAPIRegistersExternalProfile(t *testing.T) {
	repository := t.TempDir()
	for _, arguments := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "releaseplane@example.invalid"},
		{"config", "user.name", "ReleasePlane Test"},
	} {
		command := exec.Command("git", arguments...)
		command.Dir = repository
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", arguments, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(repository, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{{"add", "README.md"}, {"commit", "-qm", "fixture"}} {
		command := exec.Command("git", arguments...)
		command.Dir = repository
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", arguments, err, output)
		}
	}
	profilePath := filepath.Join(t.TempDir(), "project.yaml")
	profile := `version: 1
project:
  id: api-profile
  name: API Profile
  defaultBranch: main
  forge: local
pipeline:
  checks: []
policy:
  autonomy: validate
`
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}

	server := fixtureAPIServer(t)
	body, _ := json.Marshal(map[string]any{"path": repository, "profilePath": profilePath, "approve": true})
	request := httptest.NewRequest(http.MethodPost, "/v1/projects", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	var created ProjectDTO
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	canonicalProfile, err := filepath.EvalSymlinks(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if created.ManifestSource != "local-profile" || created.ProfilePath != canonicalProfile || !created.Approved {
		t.Fatalf("created project = %#v", created)
	}

	request = httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	request.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var listed struct {
		Projects []ProjectDTO `json:"projects"`
	}
	if response.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Projects) != 1 || listed.Projects[0].ManifestSource != "local-profile" || listed.Projects[0].ProfilePath != canonicalProfile {
		t.Fatalf("listed projects = %#v", listed.Projects)
	}

	missingProfile := filepath.Join(t.TempDir(), "missing.yaml")
	body, _ = json.Marshal(map[string]any{"path": repository, "profilePath": missingProfile, "approve": true})
	request = httptest.NewRequest(http.MethodPost, "/v1/projects", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("missing profile status = %d body=%s", response.Code, response.Body.String())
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
