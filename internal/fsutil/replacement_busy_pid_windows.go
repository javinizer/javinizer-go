//go:build windows

package fsutil

import (
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

type replacementWindowsProcessOps struct {
	openProcess     func(int) (windows.Handle, error)
	getProcessTimes func(windows.Handle, *windows.Filetime, *windows.Filetime, *windows.Filetime, *windows.Filetime) error
	closeHandle     func(windows.Handle) error
}

func realReplacementWindowsProcessOps() replacementWindowsProcessOps {
	return replacementWindowsProcessOps{
		openProcess: func(pid int) (windows.Handle, error) {
			return windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		},
		getProcessTimes: windows.GetProcessTimes,
		closeHandle:     windows.CloseHandle,
	}
}

func replacementProcessStartTimePlatform(pid int) *time.Time {
	return replacementProcessStartTimeWithOps(pid, realReplacementWindowsProcessOps())
}

func replacementProcessStartTimeWithOps(pid int, ops replacementWindowsProcessOps) *time.Time {
	if pid <= 0 {
		return nil
	}
	handle, err := ops.openProcess(pid)
	if err != nil {
		return nil
	}
	defer func() { _ = ops.closeHandle(handle) }()
	var creation, exit, kernel, user windows.Filetime
	if err := ops.getProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return nil
	}
	return replacementStartTimeFromUnixNano(creation.Nanoseconds())
}

func replacementProbePIDAliveAwarePlatform(pid int) replacementPIDLiveness {
	return replacementProbePIDAliveAwareWithOps(pid, realReplacementWindowsProcessOps())
}

func replacementProbePIDAliveAwareWithOps(pid int, ops replacementWindowsProcessOps) replacementPIDLiveness {
	if pid <= 0 {
		return replacementPIDDead
	}

	handle, err := ops.openProcess(pid)
	if err == nil {
		_ = ops.closeHandle(handle)
		return replacementPIDAlive
	}
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return replacementPIDDead
	}
	return replacementPIDUnprobeable
}
