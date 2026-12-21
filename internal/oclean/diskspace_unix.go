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
	bsize, ok := statfsUint64(st.Bsize)
	if !ok {
		return 0, fmt.Errorf("statfs %q: invalid block size %v", dir, st.Bsize)
	}
	bavail, ok := statfsUint64(st.Bavail)
	if !ok {
		return 0, fmt.Errorf("statfs %q: invalid available block count %v", dir, st.Bavail)
	}
	return availableBytesFromBlocks(bsize, bavail), nil
}

func availableBytesFromBlocks(bsize, bavail uint64) uint64 {
	if bsize != 0 && bavail > ^uint64(0)/bsize {
		return ^uint64(0)
	}
	return bsize * bavail
}

// statfsUint64 safely converts the platform-specific Statfs_t block fields.
// Field signedness varies across Unix targets; negative signed values are
// rejected instead of wrapping into huge unsigned counts.
func statfsUint64(value any) (uint64, bool) {
	switch v := value.(type) {
	case int32:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case int64:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case uint32:
		return uint64(v), true
	case uint64:
		return v, true
	default:
		return 0, false
	}
}
