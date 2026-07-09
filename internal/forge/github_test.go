package forge

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type scriptedRunner struct {
	responses []scriptedResponse
	calls     []string
}

type scriptedResponse struct {
	output string
	err    error
}

func (r *scriptedRunner) Run(_ context.Context, _ string, executable string, arguments ...string) ([]byte, error) {
	r.calls = append(r.calls, executable+" "+strings.Join(arguments, " "))
	response := r.responses[0]
	r.responses = r.responses[1:]
	return []byte(response.output), response.err
}

func TestEnsurePullRequestCreatesWhenMissing(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{},
		{},
		{err: errors.New("not found")},
		{output: "https://github.test/pull/7"},
		{output: `{"number":7,"url":"https://github.test/pull/7","state":"OPEN","headRefOid":"abc","baseRefName":"main","mergeCommit":{"oid":""}}`},
	}}
	github := GitHub{Runner: runner}
	pullRequest, err := github.EnsurePullRequest(context.Background(), "/repo", "main", "feature/test", "Feature", "Body")
	if err != nil {
		t.Fatal(err)
	}
	if pullRequest.Number != 7 || len(runner.calls) != 5 {
		t.Fatalf("pull request=%+v calls=%v", pullRequest, runner.calls)
	}
}

func TestPublishStatusUsesRepositoryAndValidatedContext(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{output: `{"nameWithOwner":"owner/repository"}`},
		{output: `{}`},
	}}
	github := GitHub{Runner: runner}
	if err := github.PublishStatus(context.Background(), "/repo", "abc123", "success", "tree deadbeef", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(runner.calls[1], "repos/owner/repository/statuses/abc123") || !strings.Contains(runner.calls[1], "context=ReleasePlane/validated") {
		t.Fatalf("unexpected status call: %s", runner.calls[1])
	}
}

func TestMergeRequiresReportedCommit(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{{}, {output: `{"state":"MERGED","mergeCommit":{"oid":"merge123"}}`}}}
	mergeSHA, err := (GitHub{Runner: runner}).Merge(context.Background(), "/repo", 9, "head123")
	if err != nil || mergeSHA != "merge123" {
		t.Fatalf("merge sha=%q err=%v", mergeSHA, err)
	}
}

func TestMergeExactUsesAtomicBaseLease(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{},
		{output: `{"number":9,"state":"OPEN","headRefOid":"head123","baseRefName":"main","baseRefOid":"base123","mergeCommit":{"oid":""}}`},
		{},
		{output: "candidate123\trefs/heads/main\n"},
	}}
	mergeSHA, err := (GitHub{Runner: runner}).MergeExact(context.Background(), "/repo", 9, "main", "base123", "head123", "candidate123")
	if err != nil || mergeSHA != "candidate123" {
		t.Fatalf("merge sha=%q err=%v calls=%v", mergeSHA, err, runner.calls)
	}
	if !strings.Contains(runner.calls[2], "--force-with-lease=refs/heads/main:base123") || !strings.Contains(runner.calls[2], "candidate123:refs/heads/main") {
		t.Fatalf("exact merge did not use lease: %s", runner.calls[2])
	}
}
