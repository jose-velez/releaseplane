package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/releaseplane/releaseplane/internal/gitguard"
)

var safeRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

type Manager struct {
	Root string
	Git  string
}

type Checkout struct {
	RunID      string `json:"runId"`
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Revision   string `json:"revision"`
	Tree       string `json:"tree"`
}

type Candidate struct {
	BaseRevision string `json:"baseRevision"`
	HeadRevision string `json:"headRevision"`
	Commit       string `json:"commit"`
	Tree         string `json:"tree"`
}

// SyntheticMerge creates a local merge commit without moving any branch. Its
// tree is the authoritative candidate tested before a governed forge merge.
func (m Manager) SyntheticMerge(ctx context.Context, repository, baseRevision, headRevision string) (Candidate, error) {
	base, err := m.ResolveRevision(ctx, repository, baseRevision)
	if err != nil {
		return Candidate{}, err
	}
	head, err := m.ResolveRevision(ctx, repository, headRevision)
	if err != nil {
		return Candidate{}, err
	}
	if base == head {
		tree, err := runGit(ctx, m.git(), repository, "rev-parse", head+"^{tree}")
		if err != nil {
			return Candidate{}, err
		}
		return Candidate{BaseRevision: base, HeadRevision: head, Commit: head, Tree: tree}, nil
	}
	tree, err := runGit(ctx, m.git(), repository, "merge-tree", "--write-tree", base, head)
	if err != nil {
		return Candidate{}, fmt.Errorf("build synthetic merge tree: %w", err)
	}
	if fields := strings.Fields(tree); len(fields) > 0 {
		tree = fields[0]
	}
	commit, err := runGitWithEnvironment(ctx, m.git(), repository, []string{
		"GIT_AUTHOR_NAME=ReleasePlane",
		"GIT_AUTHOR_EMAIL=releaseplane@localhost",
		"GIT_COMMITTER_NAME=ReleasePlane",
		"GIT_COMMITTER_EMAIL=releaseplane@localhost",
	}, "commit-tree", tree, "-p", base, "-p", head, "-m", "ReleasePlane synthetic merge candidate")
	if err != nil {
		return Candidate{}, fmt.Errorf("commit synthetic merge tree: %w", err)
	}
	return Candidate{BaseRevision: base, HeadRevision: head, Commit: commit, Tree: tree}, nil
}

// ResolveRevision returns the full commit SHA for a repository revision.
func (m Manager) ResolveRevision(ctx context.Context, repository, revision string) (string, error) {
	if revision == "" {
		revision = "HEAD"
	}
	resolved, err := runGit(ctx, m.git(), repository, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve revision %q: %w", revision, err)
	}
	return resolved, nil
}

// ReadFileAtRevision reads committed repository content without checking it out.
// The path must be repository-relative and cannot escape through dot segments.
func (m Manager) ReadFileAtRevision(ctx context.Context, repository, revision, path string) ([]byte, error) {
	cleanPath := filepath.ToSlash(filepath.Clean(path))
	if cleanPath == "." || strings.HasPrefix(cleanPath, "../") || strings.HasPrefix(cleanPath, "/") {
		return nil, fmt.Errorf("unsafe repository path %q", path)
	}
	resolved, err := m.ResolveRevision(ctx, repository, revision)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, m.git(), gitguard.InDirectory(repository, "show", resolved+":"+cleanPath)...)
	cmd.Env = controlGitEnvironment(nil)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", cleanPath, resolved, err)
	}
	return output, nil
}

// CurrentBranch returns the checked-out branch. Detached repositories return
// an empty branch without an error.
func (m Manager) CurrentBranch(ctx context.Context, repository string) (string, error) {
	branch, err := runGit(ctx, m.git(), repository, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("resolve current branch: %w", err)
	}
	return branch, nil
}

func (m Manager) Prepare(ctx context.Context, repository, runID, revision string) (Checkout, error) {
	if !safeRunID.MatchString(runID) {
		return Checkout{}, fmt.Errorf("unsafe run id %q", runID)
	}
	repository, err := filepath.Abs(repository)
	if err != nil {
		return Checkout{}, fmt.Errorf("resolve repository: %w", err)
	}
	if _, err := os.Stat(filepath.Join(repository, ".git")); err != nil {
		return Checkout{}, fmt.Errorf("%s is not a git repository: %w", repository, err)
	}
	root := m.Root
	if root == "" {
		return Checkout{}, errors.New("worktree root is required")
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return Checkout{}, fmt.Errorf("resolve worktree root: %w", err)
	}
	path := filepath.Join(root, runID)
	if !strings.HasPrefix(path, root+string(filepath.Separator)) {
		return Checkout{}, errors.New("worktree path escapes root")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Checkout{}, fmt.Errorf("create worktree root: %w", err)
	}
	if _, err := os.Stat(path); err == nil {
		return Checkout{}, fmt.Errorf("worktree path already exists: %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Checkout{}, fmt.Errorf("inspect worktree path: %w", err)
	}

	git := m.git()
	if revision == "" {
		revision = "HEAD"
	}
	resolved, err := m.ResolveRevision(ctx, repository, revision)
	if err != nil {
		return Checkout{}, fmt.Errorf("resolve revision %q: %w", revision, err)
	}
	if _, err := runGit(ctx, git, repository, "worktree", "add", "--detach", path, resolved); err != nil {
		return Checkout{}, fmt.Errorf("create worktree: %w", err)
	}
	tree, err := runGit(ctx, git, path, "rev-parse", "HEAD^{tree}")
	if err != nil {
		_ = m.Remove(context.Background(), Checkout{Path: path, Repository: repository})
		return Checkout{}, fmt.Errorf("resolve tree: %w", err)
	}
	return Checkout{RunID: runID, Repository: repository, Path: path, Revision: resolved, Tree: tree}, nil
}

func (m Manager) Remove(ctx context.Context, checkout Checkout) error {
	if checkout.Repository == "" || checkout.Path == "" {
		return errors.New("repository and worktree path are required")
	}
	_, err := runGit(ctx, m.git(), checkout.Repository, "worktree", "remove", "--force", checkout.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove worktree: %w", err)
	}
	return nil
}

func (m Manager) IsClean(ctx context.Context, repository string) (bool, error) {
	output, err := runGit(ctx, m.git(), repository, "status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(output) == "", nil
}

// ChangedPaths returns every repository-relative path whose committed content
// differs between two revisions. Rename detection is disabled deliberately so
// both the old and new path are reported; policy checks must not be bypassable
// by moving a protected file.
func (m Manager) ChangedPaths(ctx context.Context, repository, fromRevision, toRevision string) ([]string, error) {
	from, err := m.ResolveRevision(ctx, repository, fromRevision)
	if err != nil {
		return nil, fmt.Errorf("resolve changed-path base: %w", err)
	}
	to, err := m.ResolveRevision(ctx, repository, toRevision)
	if err != nil {
		return nil, fmt.Errorf("resolve changed-path head: %w", err)
	}
	cmd := exec.CommandContext(ctx, m.git(), gitguard.InDirectory(repository, "diff", "--no-ext-diff", "--no-textconv", "--name-only", "--no-renames", "-z", from, to, "--")...)
	cmd.Env = controlGitEnvironment(nil)
	output, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message != "" {
			return nil, fmt.Errorf("list changed paths: %w: %s", err, message)
		}
		return nil, fmt.Errorf("list changed paths: %w", err)
	}
	parts := bytes.Split(output, []byte{0})
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		paths = append(paths, filepath.ToSlash(string(part)))
	}
	sort.Strings(paths)
	return paths, nil
}

// CommitAll snapshots an agent repair inside an isolated checkout. It never
// moves the user's source checkout branch; the returned detached commit can be
// re-reviewed, tested, and pushed only after policy passes.
func (m Manager) CommitAll(ctx context.Context, checkout Checkout, message string) (Checkout, error) {
	clean, err := m.IsClean(ctx, checkout.Path)
	if err != nil {
		return Checkout{}, err
	}
	if clean {
		return Checkout{}, errors.New("repair produced no file changes")
	}
	if _, err := runGit(ctx, m.git(), checkout.Path, "add", "--all"); err != nil {
		return Checkout{}, fmt.Errorf("stage repair: %w", err)
	}
	if message == "" {
		message = "fix: apply ReleasePlane review findings"
	}
	if _, err := runGitWithEnvironment(ctx, m.git(), checkout.Path, []string{
		"GIT_AUTHOR_NAME=ReleasePlane",
		"GIT_AUTHOR_EMAIL=releaseplane@localhost",
		"GIT_COMMITTER_NAME=ReleasePlane",
		"GIT_COMMITTER_EMAIL=releaseplane@localhost",
	}, "commit", "--no-gpg-sign", "-m", message); err != nil {
		return Checkout{}, fmt.Errorf("commit repair: %w", err)
	}
	revision, err := m.ResolveRevision(ctx, checkout.Path, "HEAD")
	if err != nil {
		return Checkout{}, err
	}
	tree, err := runGit(ctx, m.git(), checkout.Path, "rev-parse", revision+"^{tree}")
	if err != nil {
		return Checkout{}, err
	}
	checkout.Revision = revision
	checkout.Tree = tree
	return checkout, nil
}

// PreserveRepairRevision gives a detached agent repair a stable local branch
// before its worktree is removed. It never moves an existing branch: rerunning
// with a different revision fails closed so evidence cannot silently change.
func (m Manager) PreserveRepairRevision(ctx context.Context, repository, runID, revision string) (string, error) {
	if !safeRunID.MatchString(runID) {
		return "", fmt.Errorf("unsafe run id %q", runID)
	}
	resolved, err := m.ResolveRevision(ctx, repository, revision)
	if err != nil {
		return "", err
	}
	branch := "releaseplane/repairs/" + runID
	ref := "refs/heads/" + branch
	if existing, lookupErr := runGit(ctx, m.git(), repository, "rev-parse", "--verify", ref+"^{commit}"); lookupErr == nil {
		if existing != resolved {
			return "", fmt.Errorf("repair branch %s already points to %s instead of %s", branch, existing, resolved)
		}
		return branch, nil
	}
	const zeroRevision = "0000000000000000000000000000000000000000"
	if _, err := runGit(ctx, m.git(), repository, "update-ref", ref, resolved, zeroRevision); err != nil {
		return "", fmt.Errorf("preserve repair revision on %s: %w", branch, err)
	}
	return branch, nil
}

func (m Manager) git() string {
	if m.Git != "" {
		return m.Git
	}
	return "git"
}

func runGit(ctx context.Context, git, directory string, arguments ...string) (string, error) {
	return runGitWithEnvironment(ctx, git, directory, nil, arguments...)
}

func runGitWithEnvironment(ctx context.Context, git, directory string, environment []string, arguments ...string) (string, error) {
	cmd := exec.CommandContext(ctx, git, gitguard.InDirectory(directory, arguments...)...)
	cmd.Env = controlGitEnvironment(environment)
	output, err := cmd.CombinedOutput()
	value := strings.TrimSpace(string(output))
	if err != nil {
		if value != "" {
			return "", fmt.Errorf("%w: %s", err, value)
		}
		return "", err
	}
	return value, nil
}

func controlGitEnvironment(environment []string) []string {
	result := append([]string{}, os.Environ()...)
	result = append(result, "GIT_LFS_SKIP_SMUDGE=1")
	return append(result, environment...)
}
