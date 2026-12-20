package process

import (
	"bytes"
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const sweepRounds = 5

func KillLeftovers(pid int, marker string) {
	if pid <= 0 {
		return
	}
	WaitExited(pid)
	if err := unix.Kill(-pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		return
	}
	KillMarked(marker)
}

func KillMarked(marker string) {
	if marker == "" {
		return
	}
	tag := []byte("\x00" + markerEnv + "=" + marker + "\x00")
	self := os.Getpid()
	for range sweepRounds {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		found := false
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid == self || !carries(pid, tag) {
				continue
			}
			found = true
			killPID(pid, tag)
		}
		if !found {
			return
		}
	}
}

func carries(pid int, tag []byte) bool {
	env, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return err == nil && bytes.Contains(append([]byte{0}, env...), tag)
}

func killPID(pid int, tag []byte) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	if carries(pid, tag) {
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	}
}
