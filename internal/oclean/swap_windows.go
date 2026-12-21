//go:build windows

package oclean

import (
	"os"
)

func platformRenameNoReplace(oldPath, newPath string) error {
	if _, err := os.Lstat(newPath); err == nil {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func platformExchange(aPath, bPath string) error {
	return errExchangeUnsupported
}

func platformSyncDir(dir string) error {
	_, err := os.Stat(dir)
	return err
}
