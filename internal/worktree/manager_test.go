package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestPrepareAndRemove(t *testing.T) {
	repository := createRepository(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	manager := Manager{Root: root}

	checkout, err := manager.Prepare(context.Background(), repository, "run-123", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if checkout.Revision == "" || checkout.Tree == "" {
		t.Fatalf("expected provenance, got %+v", checkout)
	}
	if _, err := os.Stat(filepath.Join(checkout.Path, "README.md")); err != nil {
		t.Fatalf("worktree missing content: %v", err)
	}
	if err := manager.Remove(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(checkout.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, got %v", err)
	}
}

func TestRejectsUnsafeRunID(t *testing.T) {
	_, err := (Manager{Root: t.TempDir()}).Prepare(context.Background(), createRepository(t), "../escape", "HEAD")
	if err == nil {
		t.Fatal("expected unsafe run id error")
	}
}

func TestIsClean(t *testing.T) {
	repository := createRepository(t)
	manager := Manager{}
	clean, err := manager.IsClean(context.Background(), repository)
	if err != nil || !clean {
		t.Fatalf("expected clean repository: clean=%v err=%v", clean, err)
	}
	if err := os.WriteFile(filepath.Join(repository, "dirty.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	clean, err = manager.IsClean(context.Background(), repository)
	if err != nil || clean {
		t.Fatalf("expected dirty repository: clean=%v err=%v", clean, err)
	}
}

func TestSyntheticMergeProducesCombinedTreeWithoutMovingBranches(t *testing.T) {
	repository := createRepository(t)
	run(t, repository, "git", "branch", "-M", "main")
	run(t, repository, "git", "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(repository, "feature.txt"), []byte("feature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "add", "feature.txt")
	run(t, repository, "git", "commit", "-qm", "feature")

	manager := Manager{}
	candidate, err := manager.SyntheticMerge(context.Background(), repository, "main", "feature")
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Commit == candidate.HeadRevision || candidate.Tree == "" {
		t.Fatalf("expected synthetic merge candidate, got %+v", candidate)
	}
	branchOutput, err := runGit(context.Background(), "git", repository, "branch", "--show-current")
	if err != nil {
		t.Fatal(err)
	}
	if branchOutput != "feature" {
		t.Fatalf("synthetic merge moved branch to %q", branchOutput)
	}
	checkout, err := (Manager{Root: filepath.Join(t.TempDir(), "worktrees")}).Prepare(context.Background(), repository, "candidate", candidate.Commit)
	if err != nil {
		t.Fatal(err)
	}
	defer (Manager{}).Remove(context.Background(), checkout)
	if _, err := os.Stat(filepath.Join(checkout.Path, "feature.txt")); err != nil {
		t.Fatalf("candidate missing feature content: %v", err)
	}
}

func TestCommitAllSnapshotsDetachedRepair(t *testing.T) {
	repository := createRepository(t)
	manager := Manager{Root: filepath.Join(t.TempDir(), "worktrees")}
	checkout, err := manager.Prepare(context.Background(), repository, "repair", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Remove(context.Background(), checkout)
	if err := os.WriteFile(filepath.Join(checkout.Path, "repair.txt"), []byte("fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := manager.CommitAll(context.Background(), checkout, "fix: test repair")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision == checkout.Revision || updated.Tree == checkout.Tree {
		t.Fatalf("repair was not snapshotted: before=%+v after=%+v", checkout, updated)
	}
	sourceHead, err := manager.ResolveRevision(context.Background(), repository, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if sourceHead != checkout.Revision {
		t.Fatalf("source branch moved from %s to %s", checkout.Revision, sourceHead)
	}
}

func TestReadFileAtRevisionPreservesCommittedBytes(t *testing.T) {
	repository := createRepository(t)
	data, err := (Manager{}).ReadFileAtRevision(context.Background(), repository, "HEAD", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "fixture\n" {
		t.Fatalf("unexpected content %q", data)
	}
	if _, err := (Manager{}).ReadFileAtRevision(context.Background(), repository, "HEAD", "../secret"); err == nil {
		t.Fatal("expected traversal rejection")
	}
}

func createRepository(t *testing.T) string {
	t.Helper()
	repository := t.TempDir()
	run(t, repository, "git", "init", "-q")
	run(t, repository, "git", "config", "user.email", "releaseplane@example.invalid")
	run(t, repository, "git", "config", "user.name", "ReleasePlane Test")
	if err := os.WriteFile(filepath.Join(repository, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "add", "README.md")
	run(t, repository, "git", "commit", "-qm", "fixture")
	return repository
}

func run(t *testing.T, directory, command string, arguments ...string) {
	t.Helper()
	cmd := exec.Command(command, arguments...)
	cmd.Dir = directory
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s", command, err, output)
	}
}
