//go:build windows

package oclean

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	rstrtmgrDLL            = windows.NewLazySystemDLL("rstrtmgr.dll")
	procRmStartSession     = rstrtmgrDLL.NewProc("RmStartSession")
	procRmRegisterResource = rstrtmgrDLL.NewProc("RmRegisterResources")
	procRmGetList          = rstrtmgrDLL.NewProc("RmGetList")
	procRmEndSession       = rstrtmgrDLL.NewProc("RmEndSession")
)

type rmUniqueProcess struct {
	ProcessID        uint32
	_                uint32
	ProcessStartTime struct {
		LowDateTime  uint32
		HighDateTime uint32
	}
}

type rmProcessInfo struct {
	Process          rmUniqueProcess
	AppName          [256]uint16
	ServiceShortName [64]uint16
	ApplicationType  uint32
	AppStatus        uint32
	TSSessionID      uint32
	Restartable      int32
}

func callWindowsErrorCode(proc *windows.LazyProc, fallback string, args ...uintptr) error {
	r1, _, callErr := proc.Call(args...)
	if r1 == 0 {
		return nil
	}
	code := syscall.Errno(r1)
	if code != 0 {
		return fmt.Errorf("%s: %w", fallback, code)
	}
	if callErr != nil {
		return fmt.Errorf("%s: %w", fallback, callErr)
	}
	return errors.New(fallback)
}

func checkWindowsOpenCodeProcesses(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("create process snapshot: %w", err)
	}
	defer windows.CloseHandle(snapshot) //nolint:errcheck

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("enumerate processes: %w", err)
	}

	pids := []string{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := windows.UTF16ToString(entry.ExeFile[:])
		if isOpenCodeProcessName(name) {
			pids = append(pids, strconv.FormatUint(uint64(entry.ProcessID), 10))
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, fmt.Errorf("enumerate processes: %w", err)
		}
	}
	sort.Strings(pids)
	return pids, nil
}

func checkWindowsFileHolders(ctx context.Context, dbPath string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := rstrtmgrDLL.Load(); err != nil {
		return nil, fmt.Errorf("Windows Restart Manager unavailable: %w", err)
	}

	var session uint32
	var sessionKey [64]uint16
	if err := callWindowsErrorCode(
		procRmStartSession,
		"RmStartSession failed",
		uintptr(unsafe.Pointer(&session)),
		0,
		uintptr(unsafe.Pointer(&sessionKey[0])),
	); err != nil {
		return nil, err
	}
	defer procRmEndSession.Call(uintptr(session))

	pathPtr, err := windows.UTF16PtrFromString(dbPath)
	if err != nil {
		return nil, fmt.Errorf("encode database path: %w", err)
	}
	files := []*uint16{pathPtr}
	if err := callWindowsErrorCode(
		procRmRegisterResource,
		"RmRegisterResources failed",
		uintptr(session),
		1,
		uintptr(unsafe.Pointer(&files[0])),
		0,
		0,
		0,
		0,
	); err != nil {
		return nil, err
	}
	runtime.KeepAlive(files)
	runtime.KeepAlive(pathPtr)

	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var needed, count, reasons uint32
		r1, _, callErr := procRmGetList.Call(
			uintptr(session),
			uintptr(unsafe.Pointer(&needed)),
			uintptr(unsafe.Pointer(&count)),
			0,
			uintptr(unsafe.Pointer(&reasons)),
		)
		if r1 != 0 && syscall.Errno(r1) != windows.ERROR_MORE_DATA {
			if code := syscall.Errno(r1); code != 0 {
				return nil, fmt.Errorf("RmGetList failed: %w", code)
			}
			return nil, fmt.Errorf("RmGetList failed: %w", callErr)
		}
		if needed == 0 {
			return []string{}, nil
		}

		procs := make([]rmProcessInfo, needed)
		count = needed
		r1, _, callErr = procRmGetList.Call(
			uintptr(session),
			uintptr(unsafe.Pointer(&needed)),
			uintptr(unsafe.Pointer(&count)),
			uintptr(unsafe.Pointer(&procs[0])),
			uintptr(unsafe.Pointer(&reasons)),
		)
		runtime.KeepAlive(procs)
		if r1 == 0 {
			pids := make([]string, 0, count)
			seen := make(map[uint32]struct{}, count)
			for i := uint32(0); i < count && i < uint32(len(procs)); i++ {
				pid := procs[i].Process.ProcessID
				if _, ok := seen[pid]; ok {
					continue
				}
				seen[pid] = struct{}{}
				pids = append(pids, strconv.FormatUint(uint64(pid), 10))
			}
			sort.Strings(pids)
			return pids, nil
		}
		if syscall.Errno(r1) == windows.ERROR_MORE_DATA {
			continue
		}
		if code := syscall.Errno(r1); code != 0 {
			return nil, fmt.Errorf("RmGetList failed: %w", code)
		}
		return nil, fmt.Errorf("RmGetList failed: %w", callErr)
	}
	return nil, errors.New("RmGetList failed: process list kept changing")
}
