package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
	SeverityLow      Severity = "low"
)

type Finding struct {
	Severity   Severity `json:"severity"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	File       string   `json:"file,omitempty"`
	Line       int      `json:"line,omitempty"`
	Confidence float64  `json:"confidence"`
	Blocking   bool     `json:"blocking"`
}

type ReviewReport struct {
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

type ReviewRequest struct {
	Repository string
	BaseBranch string
	Prompt     string
}

type Reviewer interface {
	Review(context.Context, ReviewRequest) (ReviewReport, error)
}

type RepairRequest struct {
	Repository string
	BaseBranch string
	Findings   []Finding
	Attempt    int
}

type Repairer interface {
	Repair(context.Context, RepairRequest) error
}

type CodexReviewer struct {
	Executable string
	Timeout    time.Duration
}

type CodexRepairer struct {
	Executable string
	Timeout    time.Duration
}

const (
	defaultReviewTimeout = 10 * time.Minute
	defaultRepairTimeout = 20 * time.Minute
)

func (r CodexReviewer) Review(ctx context.Context, request ReviewRequest) (ReviewReport, error) {
	if request.Repository == "" {
		return ReviewReport{}, errors.New("repository is required")
	}
	base := request.BaseBranch
	if base == "" {
		base = "main"
	}
	executable, err := r.executable()
	if err != nil {
		return ReviewReport{}, err
	}
	temporary, err := os.MkdirTemp("", "releaseplane-codex-review-")
	if err != nil {
		return ReviewReport{}, fmt.Errorf("create review directory: %w", err)
	}
	defer os.RemoveAll(temporary)
	schemaPath := filepath.Join(temporary, "review.schema.json")
	resultPath := filepath.Join(temporary, "review.json")
	if err := os.WriteFile(schemaPath, []byte(reviewSchema), 0o600); err != nil {
		return ReviewReport{}, fmt.Errorf("write review schema: %w", err)
	}
	arguments, err := codexReviewArguments(request.Repository, base, schemaPath, resultPath, request.Prompt)
	if err != nil {
		return ReviewReport{}, err
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultReviewTimeout
	}
	reviewContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(reviewContext, executable, arguments...)
	cmd.Dir = request.Repository
	cmd.Env = safeAgentEnvironment()
	output, runErr := cmd.CombinedOutput()
	if runErr != nil {
		if contextErr := reviewContext.Err(); contextErr != nil {
			return ReviewReport{}, fmt.Errorf("codex review stopped after %s: %w", timeout, contextErr)
		}
		return ReviewReport{}, fmt.Errorf("codex review failed: %w: %s", runErr, truncate(string(output), 8<<10))
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return ReviewReport{}, fmt.Errorf("read codex result: %w", err)
	}
	return ParseReviewReport(data)
}

func codexReviewArguments(repository, base, schemaPath, resultPath, customPrompt string) ([]string, error) {
	if strings.TrimSpace(repository) == "" || strings.TrimSpace(base) == "" {
		return nil, errors.New("repository and pinned review base are required")
	}
	if strings.TrimSpace(customPrompt) == "" {
		// Codex's dedicated review mode owns the review instructions and rejects a
		// positional prompt when --base is present. The output schema still gives
		// ReleasePlane deterministic, validated findings.
		return []string{
			"exec", "review",
			"--base", base,
			"--json",
			"--ephemeral",
			"--ignore-user-config",
			"--ignore-rules",
			"--output-schema", schemaPath,
			"--output-last-message", resultPath,
		}, nil
	}
	prompt := fmt.Sprintf(`Review the committed candidate at HEAD against the pinned base ref %q. Inspect the complete diff and relevant surrounding code. Report only real release risks: correctness, security, privacy, data loss, concurrency, migrations, backward compatibility, missing validation, and user-visible regressions. Do not edit files, commit, push, merge, or execute mutating commands. Mark every critical or high-severity finding as blocking. Return only the schema-constrained JSON report.`, base)
	prompt += "\n\nAdditional review instructions:\n" + strings.TrimSpace(customPrompt)
	return []string{
		"exec",
		"--sandbox", "read-only",
		"--json",
		"--ephemeral",
		"--ignore-user-config",
		"--ignore-rules",
		"--output-schema", schemaPath,
		"--output-last-message", resultPath,
		"-C", repository,
		prompt,
	}, nil
}

func ParseReviewReport(data []byte) (ReviewReport, error) {
	var report ReviewReport
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		return ReviewReport{}, fmt.Errorf("decode review report: %w", err)
	}
	for index, finding := range report.Findings {
		if finding.Title == "" || finding.Body == "" {
			return ReviewReport{}, fmt.Errorf("finding %d requires title and body", index)
		}
		if finding.Confidence < 0 || finding.Confidence > 1 {
			return ReviewReport{}, fmt.Errorf("finding %d confidence must be between 0 and 1", index)
		}
		switch finding.Severity {
		case SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow:
		default:
			return ReviewReport{}, fmt.Errorf("finding %d has invalid severity %q", index, finding.Severity)
		}
	}
	return report, nil
}

func (r CodexReviewer) executable() (string, error) {
	return findCodex(r.Executable)
}

func (r CodexRepairer) Repair(ctx context.Context, request RepairRequest) error {
	if request.Repository == "" {
		return errors.New("repository is required")
	}
	executable, err := findCodex(r.Executable)
	if err != nil {
		return err
	}
	findings, err := json.Marshal(request.Findings)
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf(`Fix the release-blocking review findings below. Work only inside this checkout. Preserve intended behavior, add or update focused tests where appropriate, and run the smallest useful validation. Do not commit, push, merge, deploy, weaken tests, or suppress findings. This is repair attempt %d.

Base: %s
Findings: %s`, request.Attempt, request.BaseBranch, findings)
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultRepairTimeout
	}
	repairContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(repairContext, executable, "exec", "--sandbox", "workspace-write", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--json", "-C", request.Repository, prompt)
	cmd.Env = safeAgentEnvironment()
	output, runErr := cmd.CombinedOutput()
	if runErr != nil {
		if contextErr := repairContext.Err(); contextErr != nil {
			return fmt.Errorf("codex repair stopped after %s: %w", timeout, contextErr)
		}
		return fmt.Errorf("codex repair failed: %w: %s", runErr, truncate(string(output), 8<<10))
	}
	return nil
}

func safeAgentEnvironment() []string {
	names := []string{"PATH", "HOME", "CODEX_HOME", "TMPDIR", "LANG", "LC_ALL", "SHELL", "USER", "LOGNAME", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"}
	environment := make([]string, 0, len(names))
	for _, name := range names {
		if value, exists := os.LookupEnv(name); exists {
			environment = append(environment, name+"="+value)
		}
	}
	return environment
}

func findCodex(configuredExecutable string) (string, error) {
	if configuredExecutable != "" {
		return configuredExecutable, nil
	}
	if configured := os.Getenv("RELEASEPLANE_CODEX_BIN"); configured != "" {
		return configured, nil
	}
	appBinary := "/Applications/ChatGPT.app/Contents/Resources/codex"
	if info, err := os.Stat(appBinary); err == nil && !info.IsDir() {
		return appBinary, nil
	}
	if path, err := exec.LookPath("codex"); err == nil {
		return path, nil
	}
	return "", errors.New("codex executable not found; set RELEASEPLANE_CODEX_BIN")
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "\n[truncated]"
}

const reviewSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "required": ["summary", "findings"],
  "properties": {
    "summary": {"type": "string"},
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["severity", "title", "body", "file", "line", "confidence", "blocking"],
        "properties": {
          "severity": {"enum": ["critical", "high", "medium", "low"]},
          "title": {"type": "string"},
          "body": {"type": "string"},
          "file": {"type": "string"},
          "line": {"type": "integer", "minimum": 0},
          "confidence": {"type": "number", "minimum": 0, "maximum": 1},
          "blocking": {"type": "boolean"}
        }
      }
    }
  }
}`
