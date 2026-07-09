package agent

import "testing"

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
