package oclean

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
)

// ErrVacuumLocked indicates that another oclean vacuum process already holds
// the lock for the same database.
var ErrVacuumLocked = errors.New("another oclean vacuum is already running")

// errLockBusy is returned by the platform lock implementation when the lock is
// already held by another open file description/process.
var errLockBusy = errors.New("vacuum lock is busy")

// VacuumLock prevents two vacuum runs from operating on the same database at
// the same time.
type VacuumLock interface {
	Acquire(ctx context.Context, dbPath string) error
	Release() error
}

// FileVacuumLock implements VacuumLock using an OS advisory lock on a sidecar
// lock file next to the database. The lock is released automatically when the
// process exits; the sidecar file is removed on normal Release.
type FileVacuumLock struct {
	mu       sync.Mutex
	file     *os.File
	lockPath string
}

// LockPath returns the sidecar lock file path for dbPath.
func LockPath(dbPath string) string {
	return dbPath + ".oclean.lock"
}

// Acquire takes the non-blocking exclusive advisory lock for dbPath.
func (l *FileVacuumLock) Acquire(ctx context.Context, dbPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file != nil {
		return fmt.Errorf("%w for %s", ErrVacuumLocked, dbPath)
	}

	lockPath := LockPath(dbPath)
	f, err := openLockFile(lockPath)
	if err != nil {
		return fmt.Errorf("open vacuum lock %q: %w", lockPath, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("set vacuum lock permissions %q: %w", lockPath, err)
	}
	if err := lockFileExclusive(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errLockBusy) {
			return fmt.Errorf("%w for %s", ErrVacuumLocked, dbPath)
		}
		return fmt.Errorf("acquire vacuum lock %q: %w", lockPath, err)
	}

	l.file = f
	l.lockPath = lockPath
	return nil
}

// Release unlocks and closes the lock file and removes the sidecar file if it
// still refers to the same inode we locked. Release is idempotent.
func (l *FileVacuumLock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}
	f := l.file
	lockPath := l.lockPath
	l.file = nil
	l.lockPath = ""

	var errs []error
	if err := removeLockedPath(f, lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	if err := unlockFile(f); err != nil {
		errs = append(errs, err)
	}
	if err := f.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// removeLockedPath removes path only if it still points at the same file we
// hold locked, avoiding deletion of a replacement file created by someone else.
func removeLockedPath(f *os.File, path string) error {
	curInfo, err := f.Stat()
	if err != nil {
		return err
	}
	pathInfo, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(curInfo, pathInfo) {
		return nil
	}
	return os.Remove(path)
}
