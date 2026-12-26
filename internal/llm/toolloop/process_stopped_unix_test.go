//go:build unix

package toolloop_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func processStopped(t *testing.T, pid int) bool {
	t.Helper()
	for range 100 {
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) || runtime.GOOS == "linux" && processDead(t, pid) {
			return true
		}
		timer := time.NewTimer(20 * time.Millisecond)
		<-timer.C
	}
	return false
}

func processDead(t *testing.T, pid int) bool {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		t.Logf("cannot read the state of process %d: %v", pid, err)
		return false
	}
	fields := bytes.Fields(data[bytes.LastIndexByte(data, ')')+1:])
	return len(fields) > 0 && slices.Contains([]string{"Z", "X", "x"}, string(fields[0]))
}
