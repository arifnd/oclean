//go:build !windows

package oclean

import (
	"os"
)

func platformSyncDir(dir string) error {
	f, err := os.Open(dir) // #nosec G304 -- dir is the database parent directory passed for fsync.
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
