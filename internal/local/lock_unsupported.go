//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd

package local

import (
	"errors"
	"os"
)

func lockFile(_ *os.File) error {
	return errors.New("single-instance data-directory locking is unsupported on this operating system")
}

func unlockFile(_ *os.File) error { return nil }

func isLockContended(_ error) bool { return false }
