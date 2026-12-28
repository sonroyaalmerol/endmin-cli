package leftovers

import (
	"bytes"
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const sweepRounds = 5

func KillLeftovers(pid int, marker string, waitExited func(int)) error {
	if pid <= 0 {
		return nil
	}
	waitExited(pid)
	err := unix.Kill(-pid, unix.SIGKILL)
	if errors.Is(err, unix.ESRCH) {
		err = nil
	}
	return errors.Join(err, KillMarked(marker))
}

func KillMarked(marker string) error {
	if marker == "" {
		return nil
	}
	tag := []byte("\x00" + markerEnv + "=" + marker + "\x00")
	self := os.Getpid()
	var errs []error
	for range sweepRounds {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return err
		}
		found := false
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid == self || !carries(pid, tag) {
				continue
			}
			found = true
			errs = append(errs, killPID(pid, tag))
		}
		if !found {
			break
		}
	}
	return errors.Join(errs...)
}

func carries(pid int, tag []byte) bool {
	env, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return err == nil && bytes.Contains(append([]byte{0}, env...), tag)
}

func killPID(pid int, tag []byte) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	if carries(pid, tag) {
		err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		if errors.Is(err, unix.ESRCH) {
			err = nil
		}
	}
	return errors.Join(err, unix.Close(fd))
}
