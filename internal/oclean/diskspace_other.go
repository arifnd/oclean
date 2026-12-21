//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package oclean

import "fmt"

func availableDiskBytes(dir string) (uint64, error) {
	return 0, fmt.Errorf("free disk space check is not supported on this platform for %q", dir)
}
