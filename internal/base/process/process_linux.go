package process

import "golang.org/x/sys/unix"

func WaitExited(pid int) {
	var status unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, pid, &status, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
			return
		}
	}
}
