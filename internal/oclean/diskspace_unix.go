//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package oclean

import (
	"fmt"
	"syscall"
)

func availableDiskBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("statfs %q: %w", dir, err)
	}
	bsize := uint64(st.Bsize)
	bavail := uint64(st.Bavail)
	if bsize != 0 && bavail > ^uint64(0)/bsize {
		return ^uint64(0), nil
	}
	return bsize * bavail, nil
}
