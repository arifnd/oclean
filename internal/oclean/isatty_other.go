//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package oclean

func isTerminalFD(uintptr) bool {
	return false
}
