package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jose-velez/releaseplane/internal/agent"
	"github.com/jose-velez/releaseplane/internal/control"
	"github.com/jose-velez/releaseplane/internal/store"
)

type Server struct {
	Store   *store.Store
	Control *control.Service
	Token   string
	Version string
}

type ProjectDTO struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Path           string    `json:"path"`
	DefaultBranch  string    `json:"defaultBranch"`
	Forge          string    `json:"forge"`
	Approved       bool      `json:"approved"`
	ManifestDigest string    `json:"manifestDigest"`
	ManifestSource string    `json:"manifestSource"`
	ProfilePath    string    `json:"profilePath,omitempty"`
	Environments   []string  `json:"environments"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type RunDTO struct {
	ID                 string                    `json:"id"`
	ProjectID          string                    `json:"projectId"`
	Intent             string                    `json:"intent"`
	Status             string                    `json:"status"`
	Branch             string                    `json:"branch"`
	Environment        string                    `json:"environment"`
	CreatedAt          time.Time                 `json:"createdAt"`
	StartedAt          *time.Time                `json:"startedAt,omitempty"`
	FinishedAt         *time.Time                `json:"finishedAt,omitempty"`
	Error              string                    `json:"error,omitempty"`
	Steps              []StepDTO                 `json:"steps"`
	BaseSHA            string                    `json:"baseSha,omitempty"`
	HeadSHA            string                    `json:"headSha,omitempty"`
	TestedTreeSHA      string                    `json:"testedTreeSha,omitempty"`
	ArtifactDigest     string                    `json:"artifactDigest,omitempty"`
	MergeSHA           string                    `json:"mergeSha,omitempty"`
	RepairBranch       string                    `json:"repairBranch,omitempty"`
	DeploymentReceipts []store.DeploymentReceipt `json:"deploymentReceipts"`
}

type StepDTO struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Status       string               `json:"status"`
	ExitCode     *int                 `json:"exitCode,omitempty"`
	Error        string               `json:"error,omitempty"`
	Output       string               `json:"output,omitempty"`
	Review       *agent.ReviewReport  `json:"review,omitempty"`
	Reviews      []agent.ReviewReport `json:"reviews,omitempty"`
	RepairBranch string               `json:"repairBranch,omitempty"`
	StartedAt    *time.Time           `json:"startedAt,omitempty"`
	FinishedAt   *time.Time           `json:"finishedAt,omitempty"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", s.handleHealth)
	mux.Handle("/v1/projects", s.auth(http.HandlerFunc(s.handleProjects)))
	mux.Handle("/v1/runs", s.auth(http.HandlerFunc(s.handleRuns)))
	mux.Handle("/v1/runs/", s.auth(http.HandlerFunc(s.handleRun)))
	mux.Handle("/v1/approvals", s.auth(http.HandlerFunc(s.handleApprovals)))
	mux.Handle("/v1/approvals/", s.auth(http.HandlerFunc(s.handleApproval)))
	mux.Handle("/v1/events", s.auth(http.HandlerFunc(s.handleEvents)))
	return securityHeaders(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.Version, "time": time.Now().UTC()})
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		projects, err := s.Store.ListProjects(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		result := make([]ProjectDTO, 0, len(projects))
		for _, project := range projects {
			result = append(result, projectDTO(project))
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": result})
	case http.MethodPost:
		var request struct {
			Path        string `json:"path"`
			ProfilePath string `json:"profilePath,omitempty"`
			Approve     bool   `json:"approve"`
		}
		if err := decodeJSON(r, &request); err != nil {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		project, err := s.Control.RegisterProjectWithProfile(r.Context(), request.Path, request.ProfilePath, request.Approve)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, projectDTO(project))
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		runs, err := s.Store.ListRuns(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		result := make([]RunDTO, 0, len(runs))
		for _, run := range runs {
			dto, err := s.runDTO(r.Context(), run)
			if err != nil {
				writeError(w, err)
				return
			}
			result = append(result, dto)
		}
		writeJSON(w, http.StatusOK, map[string]any{"runs": result})
	case http.MethodPost:
		var request control.CreateRunInput
		if err := decodeJSON(r, &request); err != nil {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		run, err := s.Control.CreateRun(r.Context(), request)
		if err != nil {
			writeError(w, err)
			return
		}
		dto, err := s.runDTO(r.Context(), run)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, dto)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/runs/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && r.Method == http.MethodGet {
		run, err := s.Store.GetRun(r.Context(), parts[0])
		if err != nil {
			writeError(w, err)
			return
		}
		dto, err := s.runDTO(r.Context(), run)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, dto)
		return
	}
	if len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost {
		if err := s.Control.CancelRun(r.Context(), parts[0]); err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancelling"})
		return
	}
	writeProblem(w, http.StatusNotFound, "run endpoint not found")
}

func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	runID := r.URL.Query().Get("runId")
	var approvals []store.Approval
	var err error
	if runID == "" {
		approvals, err = s.Store.ListPendingApprovals(r.Context())
	} else {
		approvals, err = s.Store.ListApprovals(r.Context(), runID)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": approvals})
}

func (s *Server) handleApproval(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/approvals/"), "/")
	var request struct {
		Approved bool   `json:"approved"`
		Actor    string `json:"actor"`
		Comment  string `json:"comment"`
	}
	if err := decodeJSON(r, &request); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	if request.Actor == "" {
		request.Actor = "local-operator"
	}
	approval, err := s.Control.ResolveApproval(r.Context(), id, request.Approved, request.Actor, request.Comment)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, approval)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	runID := r.URL.Query().Get("runId")
	if runID == "" {
		writeProblem(w, http.StatusBadRequest, "runId is required")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	events, err := s.Store.ListEvents(r.Context(), runID, after)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) runDTO(ctx context.Context, run store.Run) (RunDTO, error) {
	var metadata control.RunMetadata
	if err := json.Unmarshal(run.Payload, &metadata); err != nil {
		return RunDTO{}, err
	}
	steps, err := s.Store.ListSteps(ctx, run.ID)
	if err != nil {
		return RunDTO{}, err
	}
	receipts, err := s.Store.ListDeploymentReceipts(ctx, run.ID)
	if err != nil {
		return RunDTO{}, err
	}
	stepDTOs := make([]StepDTO, 0, len(steps))
	repairBranch := ""
	for _, step := range steps {
		var evidence control.StepEvidence
		_ = json.Unmarshal(step.Payload, &evidence)
		var exitCode *int
		if len(step.Payload) > 0 && string(step.Payload) != "{}" {
			value := evidence.ExitCode
			exitCode = &value
		}
		output := evidence.Output
		if len(output) > 4096 {
			output = output[len(output)-4096:]
		}
		stepDTOs = append(stepDTOs, StepDTO{
			ID: step.ID, Name: step.Name, Status: string(step.Status), ExitCode: exitCode,
			Error: step.ErrorMessage, Output: output, Review: evidence.Report, Reviews: evidence.Reports,
			RepairBranch: evidence.RepairBranch,
			StartedAt:    step.StartedAt, FinishedAt: step.FinishedAt,
		})
		if evidence.RepairBranch != "" {
			repairBranch = evidence.RepairBranch
		}
	}
	return RunDTO{
		ID: run.ID, ProjectID: run.ProjectID, Intent: metadata.Intent,
		Status: apiRunStatus(run.Status), Branch: metadata.Branch, Environment: metadata.Environment,
		CreatedAt: run.CreatedAt, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
		Error: run.ErrorMessage, Steps: stepDTOs,
		BaseSHA: run.BaseSHA, HeadSHA: run.HeadSHA, TestedTreeSHA: run.TestedTreeSHA,
		ArtifactDigest: run.ArtifactDigest, MergeSHA: run.MergeSHA, RepairBranch: repairBranch,
		DeploymentReceipts: receipts,
	}, nil
}

func projectDTO(project store.Project) ProjectDTO {
	var metadata control.ProjectMetadata
	_ = json.Unmarshal(project.Payload, &metadata)
	result := ProjectDTO{
		ID: project.ID, Name: project.Name, Path: project.RepositoryPath,
		DefaultBranch: project.DefaultBranch, Forge: project.Forge,
		Approved: metadata.Approved, ManifestDigest: metadata.ManifestDigest,
		ManifestSource: string(control.ManifestSourceRepository),
		Environments:   metadata.Environments,
		CreatedAt:      project.CreatedAt, UpdatedAt: project.UpdatedAt,
	}
	if metadata.ManifestSource != "" {
		result.ManifestSource = string(metadata.ManifestSource)
	}
	result.ProfilePath = metadata.ProfilePath
	return result
}

func apiRunStatus(status store.RunStatus) string {
	return string(status)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.Token == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(s.Token)) != 1 {
			writeProblem(w, http.StatusUnauthorized, "valid bearer token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(r *http.Request, target any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		return fmt.Errorf("read JSON: %w", err)
	}
	if len(data) > 1<<20 {
		return errors.New("JSON body exceeds 1 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON: exactly one object is required")
	}
	return nil
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, store.ErrNotFound) {
		status = http.StatusNotFound
	} else if errors.Is(err, store.ErrConflict) {
		status = http.StatusConflict
	} else if errors.Is(err, store.ErrInvalid) || strings.Contains(err.Error(), "requires") || strings.Contains(err.Error(), "must be") || strings.Contains(err.Error(), "configured") || strings.Contains(err.Error(), "manifest") {
		status = http.StatusBadRequest
	}
	writeProblem(w, status, err.Error())
}

func methodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	writeProblem(w, http.StatusMethodNotAllowed, "method not allowed")
}

func writeProblem(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
