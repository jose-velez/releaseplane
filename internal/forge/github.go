package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/releaseplane/releaseplane/internal/gitguard"
)

type CommandRunner interface {
	Run(context.Context, string, string, ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, directory, executable string, arguments ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, executable, arguments...)
	cmd.Dir = directory
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s %s: %w: %s", executable, strings.Join(arguments, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

type GitHub struct {
	Runner CommandRunner
	GH     string
	Git    string
}

type PullRequest struct {
	Number      int    `json:"number"`
	URL         string `json:"url"`
	State       string `json:"state"`
	HeadRefOID  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	BaseRefOID  string `json:"baseRefOid"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

func (g GitHub) EnsureReady(ctx context.Context, repository string) error {
	_, err := g.run(ctx, repository, g.gh(), "auth", "status")
	if err != nil {
		return fmt.Errorf("GitHub CLI is not authenticated: %w", err)
	}
	return nil
}

func (g GitHub) PushBranch(ctx context.Context, repository, branch string) error {
	return g.PushRevision(ctx, repository, "HEAD", branch)
}

func (g GitHub) PushRevision(ctx context.Context, repository, revision, branch string) error {
	if err := g.validateBranch(ctx, repository, branch); err != nil {
		return err
	}
	if strings.TrimSpace(revision) == "" {
		return errors.New("revision is required")
	}
	_, err := g.run(ctx, repository, g.git(), "push", "--set-upstream", "origin", revision+":refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("push branch %q: %w", branch, err)
	}
	return nil
}

func (g GitHub) FetchBase(ctx context.Context, repository, branch string) (string, error) {
	if err := g.validateBranch(ctx, repository, branch); err != nil {
		return "", err
	}
	if _, err := g.run(ctx, repository, g.git(), "fetch", "--no-tags", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return "", fmt.Errorf("fetch base branch: %w", err)
	}
	output, err := g.run(ctx, repository, g.git(), "rev-parse", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve fetched base branch: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func (g GitHub) EnsurePullRequest(ctx context.Context, repository, base, branch, title, body string) (PullRequest, error) {
	if err := g.validateBranch(ctx, repository, base); err != nil {
		return PullRequest{}, err
	}
	if err := g.validateBranch(ctx, repository, branch); err != nil {
		return PullRequest{}, err
	}
	if title == "" {
		title = "Release " + branch
	}
	if body == "" {
		body = "Prepared and validated locally by ReleasePlane."
	}
	pullRequest, err := g.viewPullRequest(ctx, repository, branch)
	if err == nil {
		if pullRequest.State != "OPEN" {
			return PullRequest{}, fmt.Errorf("existing PR #%d is %s, expected OPEN", pullRequest.Number, pullRequest.State)
		}
		if pullRequest.BaseRefName != base {
			return PullRequest{}, fmt.Errorf("existing PR targets %q, expected %q", pullRequest.BaseRefName, base)
		}
		if _, updateErr := g.run(ctx, repository, g.gh(), "pr", "edit", strconv.Itoa(pullRequest.Number), "--title", title, "--body", body); updateErr != nil {
			return PullRequest{}, fmt.Errorf("update pull request #%d: %w", pullRequest.Number, updateErr)
		}
		pullRequest, err = g.viewPullRequest(ctx, repository, strconv.Itoa(pullRequest.Number))
		if err != nil {
			return PullRequest{}, fmt.Errorf("read updated pull request: %w", err)
		}
		return pullRequest, nil
	}
	if _, createErr := g.run(ctx, repository, g.gh(), "pr", "create", "--base", base, "--head", branch, "--title", title, "--body", body); createErr != nil {
		return PullRequest{}, fmt.Errorf("create pull request: %w (initial lookup: %v)", createErr, err)
	}
	pullRequest, err = g.viewPullRequest(ctx, repository, branch)
	if err != nil {
		return PullRequest{}, fmt.Errorf("read created pull request: %w", err)
	}
	return pullRequest, nil
}

func (g GitHub) PublishStatus(ctx context.Context, repository, sha, state, description, targetURL string) error {
	if state != "pending" && state != "success" && state != "failure" && state != "error" {
		return fmt.Errorf("unsupported GitHub status state %q", state)
	}
	name, err := g.RepositoryName(ctx, repository)
	if err != nil {
		return err
	}
	arguments := []string{"api", "--method", "POST", "repos/" + name + "/statuses/" + sha,
		"-f", "state=" + state, "-f", "context=ReleasePlane/validated", "-f", "description=" + truncate(description, 140)}
	if targetURL != "" {
		arguments = append(arguments, "-f", "target_url="+targetURL)
	}
	_, err = g.run(ctx, repository, g.gh(), arguments...)
	if err != nil {
		return fmt.Errorf("publish GitHub status: %w", err)
	}
	return nil
}

// Merge asks GitHub to merge through its native pull-request path. It never
// passes --admin, so branch protection, required reviews/checks, and merge
// queues remain authoritative. The preflight pins the PR identity immediately
// before submission, while --match-head-commit prevents a changed head from
// being merged.
func (g GitHub) Merge(ctx context.Context, repository string, number int, expectedBaseBranch, expectedBase, expectedHead string) (string, error) {
	if number < 1 {
		return "", errors.New("pull request number is required")
	}
	if expectedBaseBranch == "" || expectedBase == "" || expectedHead == "" {
		return "", errors.New("expected pull request base branch, base commit, and head commit are required")
	}
	pullRequest, err := g.viewPullRequest(ctx, repository, strconv.Itoa(number))
	if err != nil {
		return "", fmt.Errorf("read pull request before native merge: %w", err)
	}
	if pullRequest.State != "OPEN" {
		return "", fmt.Errorf("pull request #%d is %s, expected OPEN", number, pullRequest.State)
	}
	if pullRequest.BaseRefName != expectedBaseBranch {
		return "", fmt.Errorf("pull request base branch changed from %s to %s", expectedBaseBranch, pullRequest.BaseRefName)
	}
	if pullRequest.HeadRefOID != expectedHead {
		return "", fmt.Errorf("pull request head moved from %s to %s", expectedHead, pullRequest.HeadRefOID)
	}
	if pullRequest.BaseRefOID != "" && pullRequest.BaseRefOID != expectedBase {
		return "", fmt.Errorf("pull request base moved from %s to %s", expectedBase, pullRequest.BaseRefOID)
	}
	if _, err := g.run(ctx, repository, g.gh(), "pr", "merge", strconv.Itoa(number), "--merge", "--match-head-commit", expectedHead); err != nil {
		return "", fmt.Errorf("merge pull request #%d: %w", number, err)
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		result, err := g.viewPullRequest(ctx, repository, strconv.Itoa(number))
		if err != nil {
			return "", fmt.Errorf("read merged pull request: %w", err)
		}
		if result.HeadRefOID != expectedHead {
			return "", fmt.Errorf("pull request head moved from %s to %s while waiting for GitHub", expectedHead, result.HeadRefOID)
		}
		switch result.State {
		case "MERGED":
			if result.MergeCommit.OID == "" {
				return "", fmt.Errorf("pull request #%d did not report a merge commit", number)
			}
			return result.MergeCommit.OID, nil
		case "CLOSED":
			return "", fmt.Errorf("pull request #%d was closed without merging", number)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func (g GitHub) FetchAndVerifyTree(ctx context.Context, repository, baseBranch, mergeSHA, expectedTree string) error {
	if err := g.validateBranch(ctx, repository, baseBranch); err != nil {
		return err
	}
	if _, err := g.run(ctx, repository, g.git(), "fetch", "--no-tags", "origin", "+refs/heads/"+baseBranch+":refs/remotes/origin/"+baseBranch); err != nil {
		return fmt.Errorf("fetch merged branch: %w", err)
	}
	output, err := g.run(ctx, repository, g.git(), "rev-parse", "refs/remotes/origin/"+baseBranch+"^{commit}")
	if err != nil {
		return fmt.Errorf("resolve merged base branch: %w", err)
	}
	if actualTip := strings.TrimSpace(string(output)); actualTip != mergeSHA {
		return fmt.Errorf("merged base tip %s does not match GitHub merge commit %s", actualTip, mergeSHA)
	}
	output, err = g.run(ctx, repository, g.git(), "rev-parse", mergeSHA+"^{tree}")
	if err != nil {
		return fmt.Errorf("resolve merge tree: %w", err)
	}
	actualTree := strings.TrimSpace(string(output))
	if actualTree != expectedTree {
		return fmt.Errorf("merged tree %s does not match tested tree %s", actualTree, expectedTree)
	}
	return nil
}

func (g GitHub) RepositoryName(ctx context.Context, repository string) (string, error) {
	output, err := g.run(ctx, repository, g.gh(), "repo", "view", "--json", "nameWithOwner")
	if err != nil {
		return "", fmt.Errorf("resolve GitHub repository: %w", err)
	}
	var result struct {
		NameWithOwner string `json:"nameWithOwner"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("decode GitHub repository: %w", err)
	}
	if result.NameWithOwner == "" {
		return "", errors.New("GitHub repository did not include nameWithOwner")
	}
	return result.NameWithOwner, nil
}

func (g GitHub) CommitTitle(ctx context.Context, repository, revision string) string {
	output, err := g.run(ctx, repository, g.git(), "log", "-1", "--format=%s", revision)
	if err != nil {
		return "Release " + revision
	}
	return strings.TrimSpace(string(output))
}

func (g GitHub) viewPullRequest(ctx context.Context, repository, branch string) (PullRequest, error) {
	output, err := g.run(ctx, repository, g.gh(), "pr", "view", branch, "--json", "number,url,state,headRefOid,baseRefName,baseRefOid,mergeCommit")
	if err != nil {
		return PullRequest{}, err
	}
	var pullRequest PullRequest
	if err := json.Unmarshal(output, &pullRequest); err != nil {
		return PullRequest{}, fmt.Errorf("decode pull request: %w", err)
	}
	if pullRequest.Number < 1 {
		return PullRequest{}, errors.New("GitHub response omitted pull request number")
	}
	return pullRequest, nil
}

func (g GitHub) validateBranch(ctx context.Context, repository, branch string) error {
	if strings.TrimSpace(branch) == "" {
		return errors.New("branch is required")
	}
	if _, err := g.run(ctx, repository, g.git(), "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch %q: %w", branch, err)
	}
	return nil
}

func (g GitHub) run(ctx context.Context, directory, executable string, arguments ...string) ([]byte, error) {
	runner := g.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	if executable == g.git() {
		arguments = gitguard.Arguments(arguments...)
	}
	return runner.Run(ctx, directory, executable, arguments...)
}

func (g GitHub) gh() string {
	if g.GH != "" {
		return g.GH
	}
	return "gh"
}

func (g GitHub) git() string {
	if g.Git != "" {
		return g.Git
	}
	return "git"
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
