package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestIdentityCanonicalizesPathAndFingerprintsOrigin(t *testing.T) {
	repository := createRepository(t)
	alias := filepath.Join(t.TempDir(), "repository-link")
	if err := os.Symlink(repository, alias); err != nil {
		t.Fatal(err)
	}
	manager := Manager{}

	identity, err := manager.Identity(context.Background(), alias)
	if err != nil {
		t.Fatal(err)
	}
	canonicalRepository, err := filepath.EvalSymlinks(repository)
	if err != nil {
		t.Fatal(err)
	}
	if identity.CanonicalPath != canonicalRepository || identity.OriginIdentity != noOriginIdentity {
		t.Fatalf("Identity() = %#v", identity)
	}

	run(t, repository, "git", "remote", "add", "origin", "https://user:secret@example.invalid/owner/repository.git")
	withOrigin, err := manager.Identity(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	if withOrigin.OriginIdentity == noOriginIdentity || withOrigin.OriginIdentity == "" {
		t.Fatalf("origin was not fingerprinted: %#v", withOrigin)
	}
	if withOrigin.OriginIdentity == "https://user:secret@example.invalid/owner/repository.git" {
		t.Fatal("remote URL was persisted instead of fingerprinted")
	}

	run(t, repository, "git", "remote", "set-url", "origin", "https://example.invalid/other/repository.git")
	changed, err := manager.Identity(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	if changed.OriginIdentity == withOrigin.OriginIdentity {
		t.Fatal("changed origin did not change repository identity")
	}
}
