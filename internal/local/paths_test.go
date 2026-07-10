package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirLockIsExclusiveAndReusable(t *testing.T) {
	dataDir := t.TempDir()
	first, err := AcquireDataDirLock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	sentinel := filepath.Join(dataDir, "releaseplane.db")
	if err := os.WriteFile(sentinel, []byte("live-state"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AcquireDataDirLock(dataDir)
	if second != nil {
		_ = second.Close()
		t.Fatal("second lock unexpectedly succeeded")
	}
	if !errors.Is(err, ErrDaemonAlreadyRunning) {
		t.Fatalf("second lock error = %v", err)
	}
	after, err := os.Stat(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "live-state" || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("contending lock touched live state: contents=%q before=%v after=%v", data, before.ModTime(), after.ModTime())
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := AcquireDataDirLock(dataDir)
	if err != nil {
		t.Fatalf("lock was not reusable after close: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
	lockInfo, err := os.Stat(filepath.Join(dataDir, "daemon.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if lockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("lock mode = %o", lockInfo.Mode().Perm())
	}
}

func TestEnsureTokenIsStableAndPrivate(t *testing.T) {
	paths, err := ResolvePaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	first, err := paths.EnsureToken()
	if err != nil {
		t.Fatal(err)
	}
	second, err := paths.EnsureToken()
	if err != nil {
		t.Fatal(err)
	}
	if first != second || len(first) != 64 {
		t.Fatalf("unexpected tokens %q %q", first, second)
	}
	info, err := os.Stat(paths.Token)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token mode = %o", info.Mode().Perm())
	}
}
