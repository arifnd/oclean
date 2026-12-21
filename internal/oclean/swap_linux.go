//go:build linux

package oclean

import (
	"errors"

	"golang.org/x/sys/unix"
)

func platformRenameNoReplace(oldPath, newPath string) error {
	err := unix.Renameat2(unix.AT_FDCWD, oldPath, unix.AT_FDCWD, newPath, unix.RENAME_NOREPLACE)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return renameNoReplaceFallback(oldPath, newPath)
	}
	return err
}

func platformExchange(aPath, bPath string) error {
	err := unix.Renameat2(unix.AT_FDCWD, aPath, unix.AT_FDCWD, bPath, unix.RENAME_EXCHANGE)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) {
		return errExchangeUnsupported
	}
	return err
}
