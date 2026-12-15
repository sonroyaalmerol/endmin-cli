//go:build linux

package execrun

import (
	"syscall"
	"unsafe"
)

const (
	pPID    = 1
	wEXITED = 0x4
	wNOWAIT = 0x1000000
)

func waitExited(pid int) {
	var info [128]byte
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid), uintptr(unsafe.Pointer(&info[0])), wEXITED|wNOWAIT, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		return
	}
}
