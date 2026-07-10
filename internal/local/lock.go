package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrDaemonAlreadyRunning is returned when another process owns the data
// directory. The lock is advisory and process-scoped, so the kernel releases it
// after a crash without relying on stale PID-file cleanup.
var ErrDaemonAlreadyRunning = errors.New("ReleasePlane daemon is already running for this data directory")

// DataDirLock is the lifetime lock for one ReleasePlane installation.
//
// Keep the lock file in place after Close. Removing a flock-backed file creates
// an inode race where a third process can lock a new file while an older process
// still owns the unlinked inode.
type DataDirLock struct {
	file *os.File
}

// AcquireDataDirLock exclusively owns dataDir until the returned lock is
// closed. Only the data directory and stable lock file are touched before the
// lock is acquired; callers can safely defer all database/token reconciliation
// until this succeeds.
func AcquireDataDirLock(dataDir string) (*DataDirLock, error) {
	if dataDir == "" {
		return nil, errors.New("data directory is required")
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(absolute, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open daemon lock: %w", err)
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		if isLockContended(err) {
			return nil, fmt.Errorf("%w: %s", ErrDaemonAlreadyRunning, absolute)
		}
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	if err := os.Chmod(absolute, 0o700); err != nil {
		_ = unlockFile(file)
		_ = file.Close()
		return nil, fmt.Errorf("secure data directory: %w", err)
	}
	if err := os.Chmod(file.Name(), 0o600); err != nil {
		_ = unlockFile(file)
		_ = file.Close()
		return nil, fmt.Errorf("secure daemon lock: %w", err)
	}
	return &DataDirLock{file: file}, nil
}

// Close releases the installation lock. It is safe to call more than once.
func (l *DataDirLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	unlockErr := unlockFile(file)
	closeErr := file.Close()
	return errors.Join(unlockErr, closeErr)
}
