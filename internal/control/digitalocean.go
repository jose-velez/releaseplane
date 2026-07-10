package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type deploymentEvidence struct {
	ProviderDeploymentID string
	SourceRevisions      []string
}

// parseDigitalOceanDeploymentEvidence turns doctl's JSON response into the
// minimum provider evidence needed for a truthful source-based receipt. doctl
// has emitted both single objects and one-element arrays across versions, so
// the decoder intentionally accepts either envelope while remaining strict
// about the source revision proof.
func parseDigitalOceanDeploymentEvidence(output, expectedRevision string) (deploymentEvidence, error) {
	decoder := json.NewDecoder(bytes.NewBufferString(output))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return deploymentEvidence{}, fmt.Errorf("decode DigitalOcean deployment JSON: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return deploymentEvidence{}, errors.New("decode DigitalOcean deployment JSON: multiple values returned")
	}

	root := unwrapDigitalOceanDeployment(value)
	evidence := deploymentEvidence{ProviderDeploymentID: stringValue(root, "id")}
	revisions := map[string]struct{}{}
	collectSourceRevisions(root, revisions)
	for revision := range revisions {
		evidence.SourceRevisions = append(evidence.SourceRevisions, revision)
	}
	sort.Strings(evidence.SourceRevisions)

	expectedRevision = strings.ToLower(strings.TrimSpace(expectedRevision))
	if expectedRevision == "" {
		return deploymentEvidence{}, errors.New("expected DigitalOcean source revision is required")
	}
	if len(evidence.SourceRevisions) == 0 {
		return deploymentEvidence{}, errors.New("DigitalOcean deployment did not report a source_commit_hash; exact deployed revision is unproven")
	}
	for _, revision := range evidence.SourceRevisions {
		if strings.ToLower(revision) == expectedRevision {
			return evidence, nil
		}
	}
	return deploymentEvidence{}, fmt.Errorf(
		"DigitalOcean source revisions %s do not include intended revision %s",
		strings.Join(evidence.SourceRevisions, ", "), expectedRevision,
	)
}

func unwrapDigitalOceanDeployment(value any) map[string]any {
	switch typed := value.(type) {
	case []any:
		if len(typed) == 1 {
			return unwrapDigitalOceanDeployment(typed[0])
		}
	case map[string]any:
		if deployment, ok := typed["deployment"]; ok {
			if object, ok := deployment.(map[string]any); ok {
				return object
			}
		}
		return typed
	}
	return nil
}

func collectSourceRevisions(value any, revisions map[string]struct{}) {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			collectSourceRevisions(item, revisions)
		}
	case map[string]any:
		for key, item := range typed {
			normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
			if normalized == "source_commit_hash" || normalized == "sourcecommithash" {
				if revision, ok := item.(string); ok {
					revision = strings.TrimSpace(revision)
					if revision != "" {
						revisions[revision] = struct{}{}
					}
				}
			}
			collectSourceRevisions(item, revisions)
		}
	}
}

func stringValue(object map[string]any, key string) string {
	if object == nil {
		return ""
	}
	value, _ := object[key].(string)
	return strings.TrimSpace(value)
}
