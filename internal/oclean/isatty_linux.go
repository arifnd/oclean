//go:build linux

package oclean

import (
	"syscall"
	"unsafe"
)

func isTerminalFD(fd uintptr) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&termios))) // #nosec G103 -- standard-library terminal ioctl on a local termios struct.
	return errno == 0
}
