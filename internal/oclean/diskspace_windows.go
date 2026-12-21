//go:build windows

package oclean

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	kernel32Disk            = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = kernel32Disk.NewProc("GetDiskFreeSpaceExW")
)

func availableDiskBytes(dir string) (uint64, error) {
	path, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, fmt.Errorf("encode path %q: %w", dir, err)
	}
	var freeAvail, totalBytes, totalFree uint64
	r1, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return 0, fmt.Errorf("GetDiskFreeSpaceExW %q: %w", dir, callErr)
	}
	return freeAvail, nil
}
