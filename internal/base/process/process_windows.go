//go:build windows

package process

import (
	"golang.org/x/sys/windows"
)

// WaitExited blocks until the process has exited. The process handle is opened
// with SYNCHRONIZE only, so waiting on it never reaps or otherwise disturbs the
// exec.Cmd handle that owns the real process handle.
func WaitExited(pid int) {
	if pid <= 0 {
		return
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer func() {
		if closeErr := windows.CloseHandle(handle); closeErr != nil {
			return
		}
	}()
	if _, waitErr := windows.WaitForSingleObject(handle, windows.INFINITE); waitErr != nil {
		return
	}
}
