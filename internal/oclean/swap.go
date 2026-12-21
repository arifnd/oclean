package oclean

import (
	"errors"
	"os"
)

// errExchangeUnsupported indicates the filesystem/platform cannot atomically
// exchange two paths; callers must use the marker-protected two-step fallback.
var errExchangeUnsupported = errors.New("atomic exchange unsupported")

// SwapHelper performs platform rename operations with explicit overwrite
// safety. The default implementation is PlatformSwapHelper; tests may inject
// an alternative to exercise fallback paths.
type SwapHelper interface {
	RenameNoReplace(oldPath, newPath string) error
	Exchange(aPath, bPath string) error
	SyncDir(dir string) error
}

// PlatformSwapHelper implements SwapHelper with platform-specific syscalls
// and conservative fallbacks.
type PlatformSwapHelper struct{}

func (PlatformSwapHelper) RenameNoReplace(oldPath, newPath string) error {
	return platformRenameNoReplace(oldPath, newPath)
}

func (PlatformSwapHelper) Exchange(aPath, bPath string) error {
	return platformExchange(aPath, bPath)
}

func (PlatformSwapHelper) SyncDir(dir string) error {
	return platformSyncDir(dir)
}

func renameNoReplaceFallback(oldPath, newPath string) error {
	if _, err := os.Lstat(newPath); err == nil {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func isExchangeUnsupported(err error) bool {
	return errors.Is(err, errExchangeUnsupported)
}
