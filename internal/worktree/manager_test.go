package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

func TestControlPlaneGitDisablesHooksAndFSMonitor(t *testing.T) {
	repository := createRepository(t)
	sentinelRoot := t.TempDir()
	hookSentinel := filepath.Join(sentinelRoot, "hook-ran")
	monitorSentinel := filepath.Join(sentinelRoot, "monitor-ran")
	hooks := filepath.Join(repository, ".git", "hooks")
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(fmt.Sprintf("#!/bin/sh\nprintf ran > %q\n", hookSentinel)), 0o700); err != nil {
		t.Fatal(err)
	}
	monitor := filepath.Join(sentinelRoot, "fsmonitor")
	if err := os.WriteFile(monitor, []byte(fmt.Sprintf("#!/bin/sh\nprintf ran > %q\nprintf '{}\\n'\n", monitorSentinel)), 0o700); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "config", "core.fsmonitor", monitor)

	manager := Manager{Root: filepath.Join(t.TempDir(), "worktrees")}
	checkout, err := manager.Prepare(context.Background(), repository, "guarded", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Remove(context.Background(), checkout)
	if _, err := manager.IsClean(context.Background(), checkout.Path); err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{hookSentinel, monitorSentinel} {
		if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
			t.Fatalf("repository executable configuration ran: %s (stat err: %v)", sentinel, err)
		}
	}
}

func TestCommitAllDoesNotRunConfiguredLFSFilter(t *testing.T) {
	repository := createRepository(t)
	sentinel := filepath.Join(t.TempDir(), "lfs-filter-ran")
	filter := filepath.Join(t.TempDir(), "lfs-filter")
	if err := os.WriteFile(filter, []byte(fmt.Sprintf("#!/bin/sh\nprintf ran > %q\ncat\n", sentinel)), 0o700); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "config", "filter.lfs.clean", filter)
	run(t, repository, "git", "config", "filter.lfs.smudge", filter)
	run(t, repository, "git", "config", "filter.lfs.required", "true")

	manager := Manager{Root: filepath.Join(t.TempDir(), "worktrees")}
	checkout, err := manager.Prepare(context.Background(), repository, "lfs-guarded", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Remove(context.Background(), checkout)
	if err := os.WriteFile(filepath.Join(checkout.Path, ".gitattributes"), []byte("*.txt filter=lfs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout.Path, "repair.txt"), []byte("raw repair\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CommitAll(context.Background(), checkout, "fix: guarded repair"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("Git LFS filter executed (stat err: %v)", err)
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

func TestChangedPathsBetweenRevisions(t *testing.T) {
	repository := createRepository(t)
	manager := Manager{}
	before, err := manager.ResolveRevision(context.Background(), repository, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repository, ".github", "workflows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, ".github", "workflows", "ci.yml"), []byte("name: CI\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "README.md"), []byte("updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "add", "--all")
	run(t, repository, "git", "commit", "-qm", "update files")
	after, err := manager.ResolveRevision(context.Background(), repository, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	paths, err := manager.ChangedPaths(context.Background(), repository, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".github/workflows/ci.yml", "README.md"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("ChangedPaths() = %#v, want %#v", paths, want)
	}
}

func TestChangedPathsReportsBothSidesOfRename(t *testing.T) {
	repository := createRepository(t)
	manager := Manager{}
	if err := os.MkdirAll(filepath.Join(repository, ".github"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, ".github", "policy.yml"), []byte("protected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "add", "--all")
	run(t, repository, "git", "commit", "-qm", "add protected file")
	before, err := manager.ResolveRevision(context.Background(), repository, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	run(t, repository, "git", "mv", ".github/policy.yml", "policy.yml")
	run(t, repository, "git", "commit", "-qm", "move protected file")
	after, err := manager.ResolveRevision(context.Background(), repository, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	paths, err := manager.ChangedPaths(context.Background(), repository, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".github/policy.yml", "policy.yml"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("ChangedPaths() = %#v, want %#v", paths, want)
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

func TestPreserveRepairRevisionCreatesStableLocalBranch(t *testing.T) {
	repository := createRepository(t)
	manager := Manager{Root: filepath.Join(t.TempDir(), "worktrees")}
	checkout, err := manager.Prepare(context.Background(), repository, "repair-preserved", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Remove(context.Background(), checkout)
	if err := os.WriteFile(filepath.Join(checkout.Path, "repair.txt"), []byte("fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repaired, err := manager.CommitAll(context.Background(), checkout, "fix: preserve repair")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := manager.PreserveRepairRevision(context.Background(), repository, "run-123", repaired.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "releaseplane/repairs/run-123" {
		t.Fatalf("branch = %q", branch)
	}
	resolved, err := manager.ResolveRevision(context.Background(), repository, branch)
	if err != nil || resolved != repaired.Revision {
		t.Fatalf("preserved revision = %q, %v; want %q", resolved, err, repaired.Revision)
	}
	if again, err := manager.PreserveRepairRevision(context.Background(), repository, "run-123", repaired.Revision); err != nil || again != branch {
		t.Fatalf("idempotent preserve = %q, %v", again, err)
	}
	if _, err := manager.PreserveRepairRevision(context.Background(), repository, "run-123", checkout.Revision); err == nil {
		t.Fatal("expected existing repair branch mismatch to fail closed")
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
