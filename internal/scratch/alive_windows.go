//go:build windows

package scratch

import (
	"errors"

	"golang.org/x/sys/windows"
)

const stillActive = 259

// processAlive reports whether pid still names a running process. Windows has no
// signal-0 probe, so the handle is opened with query and synchronize rights and
// its exit code is read: STILL_ACTIVE means the process is running. A
// WAIT_OBJECT_0 from a zero-timeout wait also means the process has exited, and
// ERROR_ACCESS_DENIED means the process exists but is owned by another user.
func processAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_ACCESS_DENIED):
			return true
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
			return false
		default:
			return true
		}
	}
	defer func() {
		if closeErr := windows.CloseHandle(handle); closeErr != nil {
			return
		}
	}()
	if event, waitErr := windows.WaitForSingleObject(handle, 0); waitErr == nil && event == windows.WAIT_OBJECT_0 {
		return false
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return true
	}
	return code == stillActive
}
