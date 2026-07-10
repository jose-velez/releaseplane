package control

import (
	"strings"
	"testing"
)

func TestParseDigitalOceanDeploymentEvidence(t *testing.T) {
	sha := "9a4df0b8e161e323bc3cdf1dc71878080fe144fa"
	for _, test := range []struct {
		name   string
		output string
	}{
		{
			name:   "deployment envelope",
			output: `{"deployment":{"id":"deployment-1","services":[{"name":"web","source_commit_hash":"` + sha + `"}]}}`,
		},
		{
			name:   "doctl array",
			output: `[{"id":"deployment-2","services":[{"source_commit_hash":"` + sha + `"}],"jobs":[{"source_commit_hash":"other-repository-sha"}]}]`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			evidence, err := parseDigitalOceanDeploymentEvidence(test.output, sha)
			if err != nil {
				t.Fatal(err)
			}
			if evidence.ProviderDeploymentID == "" || len(evidence.SourceRevisions) == 0 {
				t.Fatalf("evidence = %#v", evidence)
			}
		})
	}
}

func TestParseDigitalOceanDeploymentEvidenceFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name   string
		output string
		want   string
	}{
		{name: "invalid JSON", output: `not-json`, want: "decode"},
		{name: "missing source", output: `[{"id":"deployment"}]`, want: "unproven"},
		{name: "wrong source", output: `[{"services":[{"source_commit_hash":"wrong"}]}]`, want: "do not include"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseDigitalOceanDeploymentEvidence(test.output, "expected")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}
