package agent

import (
	"strings"
	"testing"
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
	for _, expected := range []string{"--sandbox\nread-only", "--output-schema\n/tmp/schema.json", "-C\n/repo", `pinned base ref "origin/main"`} {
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
