package local

import (
	"os"
	"testing"
)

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
