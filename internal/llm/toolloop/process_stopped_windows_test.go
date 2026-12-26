//go:build windows

package toolloop_test

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func processStopped(t *testing.T, pid int) bool {
	t.Helper()
	for range 100 {
		if processExited(t, pid) {
			return true
		}
		timer := time.NewTimer(20 * time.Millisecond)
		<-timer.C
	}
	return false
}

func processExited(t *testing.T, pid int) bool {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return true
	}
	defer func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Errorf("cannot close the handle of process %d: %v", pid, err)
		}
	}()
	event, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		t.Logf("cannot wait for process %d: %v", pid, err)
		return false
	}
	return event == windows.WAIT_OBJECT_0
}
