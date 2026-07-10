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

func TestEnsurePullRequestRefreshesExistingEvidence(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{},
		{},
		{output: `{"number":7,"url":"https://github.test/pull/7","state":"OPEN","headRefOid":"abc","baseRefName":"main","baseRefOid":"base","mergeCommit":{"oid":""}}`},
		{},
		{output: `{"number":7,"url":"https://github.test/pull/7","state":"OPEN","headRefOid":"abc","baseRefName":"main","baseRefOid":"base","mergeCommit":{"oid":""}}`},
	}}
	pullRequest, err := (GitHub{Runner: runner}).EnsurePullRequest(context.Background(), "/repo", "main", "feature/test", "Fresh title", "Fresh tested-tree evidence")
	if err != nil {
		t.Fatal(err)
	}
	if pullRequest.Number != 7 || !strings.Contains(runner.calls[3], "pr edit 7") || !strings.Contains(runner.calls[3], "Fresh tested-tree evidence") {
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
	runner := &scriptedRunner{responses: []scriptedResponse{
		{output: `{"number":9,"state":"OPEN","headRefOid":"head123","baseRefName":"main","baseRefOid":"base123","mergeCommit":{"oid":""}}`},
		{},
		{output: `{"number":9,"state":"MERGED","headRefOid":"head123","baseRefName":"main","baseRefOid":"base123","mergeCommit":{"oid":"merge123"}}`},
	}}
	mergeSHA, err := (GitHub{Runner: runner}).Merge(context.Background(), "/repo", 9, "main", "base123", "head123")
	if err != nil || mergeSHA != "merge123" {
		t.Fatalf("merge sha=%q err=%v", mergeSHA, err)
	}
	if !strings.Contains(runner.calls[1], "--match-head-commit head123") || !strings.Contains(runner.calls[1], "--merge") || strings.Contains(runner.calls[1], "--admin") {
		t.Fatalf("native merge did not preserve GitHub governance: %s", runner.calls[1])
	}
}

func TestGitCommandsDisableHooksAndFSMonitor(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{{}, {}}}
	if err := (GitHub{Runner: runner}).PushRevision(context.Background(), "/repo", "abc123", "feature/test"); err != nil {
		t.Fatal(err)
	}
	for _, call := range runner.calls {
		if strings.HasPrefix(call, "git ") && (!strings.Contains(call, "-c core.hooksPath=/dev/null") || !strings.Contains(call, "-c core.fsmonitor=false")) {
			t.Fatalf("unguarded Git call: %s", call)
		}
	}
}

func TestMergeRejectsMovedBaseBeforeNativeMerge(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{output: `{"number":9,"state":"OPEN","headRefOid":"head123","baseRefName":"main","baseRefOid":"moved456","mergeCommit":{"oid":""}}`},
	}}
	_, err := (GitHub{Runner: runner}).Merge(context.Background(), "/repo", 9, "main", "base123", "head123")
	if err == nil || !strings.Contains(err.Error(), "base moved") || len(runner.calls) != 1 {
		t.Fatalf("Merge() error=%v calls=%v", err, runner.calls)
	}
}

func TestFetchAndVerifyTreeRequiresMergedCommitAtBaseTip(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{},
		{},
		{output: "different-tip\n"},
	}}
	err := (GitHub{Runner: runner}).FetchAndVerifyTree(context.Background(), "/repo", "main", "merge123", "tree123")
	if err == nil || !strings.Contains(err.Error(), "does not match GitHub merge commit") {
		t.Fatalf("FetchAndVerifyTree() error=%v calls=%v", err, runner.calls)
	}
}
