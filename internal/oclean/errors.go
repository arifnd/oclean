package oclean

import (
	"errors"
	"fmt"
	"syscall"
)

// Sentinel failure classes. Use errors.Is to distinguish command failures
// without matching user-facing text.
var (
	ErrOpenCodeRunning  = errors.New("opencode is running")
	ErrDatabaseBusy     = errors.New("database is in use")
	ErrCheckUnavailable = errors.New("safety check unavailable")
	ErrIntegrityFailed  = errors.New("integrity check failed")
	ErrBackupFailed     = errors.New("backup failed")
	ErrDiskSpace        = errors.New("insufficient disk space")
	ErrDatabaseNotFound = errors.New("database not found")
	ErrDatabaseAccess   = errors.New("cannot access database")
	ErrDatabaseRead     = errors.New("failed to read database")
	ErrCheckpointFailed = errors.New("WAL checkpoint failed")
	ErrVacuumFailed     = errors.New("vacuum failed")
	ErrLockFailed       = errors.New("vacuum lock failed")
	ErrSwapFailed       = errors.New("swap failed")
	ErrSwapRecovery     = errors.New("swap recovery required")
	ErrStagingFailed    = errors.New("staging failed")
)

// RunError is a typed command failure with stable user-facing text and
// structured context. Kind identifies the failure class for errors.Is, Err
// preserves the underlying error for errors.Is/As, and fields such as Path,
// PIDs, and Tool carry structured context where useful.
type RunError struct {
	Kind    error
	Message string
	Path    string
	Tool    string
	PIDs    []string
	Err     error
}

// Error returns the preserved user-facing message.
func (e *RunError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Kind != nil && e.Err != nil {
		return fmt.Sprintf("%v: %v", e.Kind, e.Err)
	}
	if e.Kind != nil {
		return e.Kind.Error()
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "unknown failure"
}

// Unwrap exposes the underlying error to errors.Is and errors.As.
func (e *RunError) Unwrap() error {
	return e.Err
}

// Is matches both the failure class and any wrapped underlying error.
func (e *RunError) Is(target error) bool {
	if target == nil {
		return false
	}
	if e.Kind != nil && target == e.Kind {
		return true
	}
	return e.Err != nil && errors.Is(e.Err, target)
}

func diskFullError(path string, err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return &RunError{
			Kind:    ErrDiskSpace,
			Message: err.Error(),
			Path:    path,
			Err:     err,
		}
	}
	return err
}
