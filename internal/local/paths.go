package local

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Paths struct {
	DataDir      string
	DaemonLock   string
	Database     string
	Token        string
	Worktrees    string
	RunArtifacts string
}

func DefaultDataDir() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("RELEASEPLANE_DATA_DIR")); configured != "" {
		return filepath.Abs(configured)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".releaseplane"), nil
}

func ResolvePaths(dataDir string) (Paths, error) {
	if dataDir == "" {
		var err error
		dataDir, err = DefaultDataDir()
		if err != nil {
			return Paths{}, err
		}
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve data directory: %w", err)
	}
	return Paths{
		DataDir:      absolute,
		DaemonLock:   filepath.Join(absolute, "daemon.lock"),
		Database:     filepath.Join(absolute, "releaseplane.db"),
		Token:        filepath.Join(absolute, "api-token"),
		Worktrees:    filepath.Join(absolute, "worktrees"),
		RunArtifacts: filepath.Join(absolute, "runs"),
	}, nil
}

func (p Paths) Ensure() error {
	for _, directory := range []string{p.DataDir, p.Worktrees, p.RunArtifacts} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", directory, err)
		}
		if err := os.Chmod(directory, 0o700); err != nil {
			return fmt.Errorf("secure %s: %w", directory, err)
		}
	}
	return nil
}

func (p Paths) EnsureToken() (string, error) {
	if data, err := os.ReadFile(p.Token); err == nil {
		token := strings.TrimSpace(string(data))
		if len(token) < 32 {
			return "", errors.New("existing API token is unexpectedly short")
		}
		if err := os.Chmod(p.Token, 0o600); err != nil {
			return "", err
		}
		return token, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read API token: %w", err)
	}
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate API token: %w", err)
	}
	token := hex.EncodeToString(buffer)
	file, err := os.OpenFile(p.Token, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return p.EnsureToken()
	}
	if err != nil {
		return "", fmt.Errorf("create API token: %w", err)
	}
	if _, err := file.WriteString(token + "\n"); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write API token: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	return token, nil
}
