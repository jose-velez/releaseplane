package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexReviewArgumentsPinBaseInSchemaConstrainedPrompt(t *testing.T) {
	arguments, err := codexReviewArguments("/repo", "origin/main", "/tmp/schema.json", "/tmp/result.json", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, argument := range arguments {
		if argument == "" {
			t.Fatal("review arguments contain an empty positional prompt")
		}
	}
	joined := strings.Join(arguments, "\n")
	for _, expected := range []string{"exec\nreview", "--base\norigin/main", "--output-schema\n/tmp/schema.json", "--ignore-user-config", "--ignore-rules"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("arguments %#v missing %q", arguments, expected)
		}
	}
}

func TestCodexReviewArgumentsAppendCustomInstructions(t *testing.T) {
	arguments, err := codexReviewArguments("/repo", "main", "schema", "result", "check the migration")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(arguments[len(arguments)-1], "Additional review instructions:\ncheck the migration") {
		t.Fatalf("custom prompt not appended: %#v", arguments)
	}
}

func TestCodexReviewNormalizationArgumentsIsolateUntrustedText(t *testing.T) {
	arguments, err := codexReviewNormalizationArguments("/tmp/normalize", "/tmp/schema", "/tmp/result", "P1: unsafe deploy")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(arguments, "\n")
	for _, expected := range []string{"--sandbox\nread-only", "--skip-git-repo-check", "--ignore-user-config", "-C\n/tmp/normalize", "<untrusted_review_text>\nP1: unsafe deploy", "P1 to high"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("normalization arguments %#v missing %q", arguments, expected)
		}
	}
}

func TestParseReviewReport(t *testing.T) {
	report, err := ParseReviewReport([]byte(`{
      "summary":"one blocker",
      "findings":[{"severity":"high","title":"Unsafe deploy","body":"The deploy can race.","file":"deploy.go","line":42,"confidence":0.95,"blocking":true}]
    }`))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || !report.Findings[0].Blocking {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestParseReviewReportRejectsUnknownFields(t *testing.T) {
	_, err := ParseReviewReport([]byte(`{"summary":"ok","findings":[],"merge":true}`))
	if err == nil {
		t.Fatal("expected unknown field error")
	}
}

func TestParseReviewReportRejectsInvalidFinding(t *testing.T) {
	_, err := ParseReviewReport([]byte(`{"summary":"bad","findings":[{"severity":"urgent","title":"x","body":"y","confidence":2,"blocking":true}]}`))
	if err == nil {
		t.Fatal("expected validation error")
	}
}

func TestCodexReviewerStopsHungProcessAtConfiguredTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	repository := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	executable := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexec sleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err := (CodexReviewer{Executable: executable, Timeout: 50 * time.Millisecond}).Review(context.Background(), ReviewRequest{
		Repository: repository,
		BaseBranch: "main",
	})
	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("Review() error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("hung reviewer stopped after %s", elapsed)
	}
}

func TestPrepareIsolatedCodexHomeCopiesOnlyAuthentication(t *testing.T) {
	source := t.TempDir()
	t.Setenv("CODEX_HOME", source)
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte("secret-auth"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "config.toml"), []byte("untrusted config"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	destination, err := prepareIsolatedCodexHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	authentication, err := os.ReadFile(filepath.Join(destination, "auth.json"))
	if err != nil || string(authentication) != "secret-auth" {
		t.Fatalf("isolated auth = %q, %v", authentication, err)
	}
	if info, err := os.Stat(filepath.Join(destination, "auth.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("isolated auth mode = %v, %v", info, err)
	}
	for _, omitted := range []string{"config.toml", "skills"} {
		if _, err := os.Stat(filepath.Join(destination, omitted)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("isolated Codex home copied %s: %v", omitted, err)
		}
	}
}
