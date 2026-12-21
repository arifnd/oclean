//go:build windows

package oclean

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	fileFlagOpenReparse     = 0x00200000
	fileAttributeReparse    = 0x00000400
	fileShareAll            = 0x00000007
)

var (
	kernel32DLL    = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32DLL.NewProc("LockFileEx")
	procUnlockFile = kernel32DLL.NewProc("UnlockFileEx")
)

func openLockFile(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		fileShareAll,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|fileFlagOpenReparse,
		0,
	)
	if err != nil {
		return nil, err
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	if attrs&fileAttributeReparse != 0 {
		_ = syscall.CloseHandle(h)
		return nil, fmt.Errorf("lock path %q is a reparse point or symlink", path)
	}
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		_ = syscall.CloseHandle(h)
		return nil, errors.New("invalid lock file handle")
	}
	return f, nil
}

func lockFileExclusive(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, callErr := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock|lockfileFailImmediately,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 == 0 {
		if errors.Is(callErr, syscall.Errno(33)) { // ERROR_LOCK_VIOLATION
			return errLockBusy
		}
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return callErr
		}
		return errors.New("LockFileEx failed")
	}
	return nil
}

func unlockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, callErr := procUnlockFile.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 == 0 {
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return callErr
		}
		return errors.New("UnlockFileEx failed")
	}
	return nil
}
