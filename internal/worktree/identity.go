package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

const noOriginIdentity = "none"

// RepositoryIdentity is the immutable local and remote identity of a Git
// checkout. OriginIdentity is a digest so credentials embedded in a remote URL
// are never persisted in run metadata or exposed through the API.
type RepositoryIdentity struct {
	CanonicalPath  string `json:"canonicalPath"`
	OriginIdentity string `json:"originIdentity"`
}

// Identity resolves a repository through symlinks and fingerprints every
// configured fetch and push URL for origin. A repository without origin has an
// explicit stable identity rather than an ambiguous empty value.
func (m Manager) Identity(ctx context.Context, repository string) (RepositoryIdentity, error) {
	absolute, err := filepath.Abs(repository)
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("resolve repository path: %w", err)
	}
	topLevel, err := runGit(ctx, m.git(), absolute, "rev-parse", "--show-toplevel")
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("resolve repository root: %w", err)
	}
	canonicalPath, err := filepath.EvalSymlinks(topLevel)
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("canonicalize repository root: %w", err)
	}
	canonicalPath = filepath.Clean(canonicalPath)

	remotes, err := runGit(ctx, m.git(), canonicalPath, "remote")
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("list repository remotes: %w", err)
	}
	hasOrigin := false
	for _, remote := range strings.Fields(remotes) {
		if remote == "origin" {
			hasOrigin = true
			break
		}
	}
	if !hasOrigin {
		return RepositoryIdentity{CanonicalPath: canonicalPath, OriginIdentity: noOriginIdentity}, nil
	}

	fetchURLs, err := runGit(ctx, m.git(), canonicalPath, "remote", "get-url", "--all", "origin")
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("resolve origin fetch URLs: %w", err)
	}
	pushURLs, err := runGit(ctx, m.git(), canonicalPath, "remote", "get-url", "--push", "--all", "origin")
	if err != nil {
		return RepositoryIdentity{}, fmt.Errorf("resolve origin push URLs: %w", err)
	}
	fetch := nonemptyLines(fetchURLs)
	push := nonemptyLines(pushURLs)
	hash := sha256.New()
	_, _ = hash.Write([]byte("fetch\x00" + strings.Join(fetch, "\x00") + "\x00push\x00" + strings.Join(push, "\x00")))
	return RepositoryIdentity{
		CanonicalPath:  canonicalPath,
		OriginIdentity: "sha256:" + hex.EncodeToString(hash.Sum(nil)),
	}, nil
}

func nonemptyLines(value string) []string {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			result = append(result, line)
		}
	}
	sort.Strings(result)
	return result
}
