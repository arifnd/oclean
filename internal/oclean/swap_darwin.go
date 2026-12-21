//go:build darwin

package oclean

import (
	"errors"

	"golang.org/x/sys/unix"
)

func platformRenameNoReplace(oldPath, newPath string) error {
	err := unix.RenamexNp(oldPath, newPath, unix.RENAME_EXCL)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return renameNoReplaceFallback(oldPath, newPath)
	}
	return err
}

func platformExchange(aPath, bPath string) error {
	err := unix.RenamexNp(aPath, bPath, unix.RENAME_SWAP)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) {
		return errExchangeUnsupported
	}
	return err
}
