//go:build linux && (amd64 || arm64)

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Only the locked thread transitions into the restricted program. Landlock
// requires ABI 3 to cover truncation as well as ordinary file writes.
func runRestricted(path string, argv []string, root string, write bool) (int, error) {
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return 0, err
	}
	if err := restrictWrites(root, write); err != nil {
		return 0, err
	}
	if err := restrictSockets(); err != nil {
		return 0, err
	}
	return 0, unix.Exec(path, argv, os.Environ())
}

const fileWrites = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_REFER | unix.LANDLOCK_ACCESS_FS_TRUNCATE

var landlockABI = sync.OnceValue(func() int {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(abi)
})

// Enforced says whether this system can hold commands to a Policy. ABI 3 is
// the first that covers truncation.
func Enforced() bool { return landlockABI() >= 3 }

func runConfined(path string, argv []string, policy Policy) error {
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	mask := uint64(fileWrites | unix.LANDLOCK_ACCESS_FS_READ_FILE)
	ruleset, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&mask)), unsafe.Sizeof(mask), 0)
	if errno != 0 {
		return errno
	}
	for _, dir := range policy.Write {
		if err := allowBeneath(ruleset, dir, unix.O_DIRECTORY, fileWrites); err != nil && !skippable(err) {
			return fmt.Errorf("allow writes in %s: %w", dir, err)
		}
	}
	if err := allowReads(ruleset, "/", policy.Hide); err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleset, 0, 0); errno != 0 {
		return errno
	}
	return unix.Exec(path, argv, os.Environ())
}

// allowReads allows dir but for what is hidden in it. Rules only ever allow,
// so a directory with something hidden is allowed entry by entry.
func allowReads(ruleset uintptr, dir string, hide []string) error {
	var within []string
	for _, hidden := range hide {
		if hidden == dir {
			return nil
		}
		if contains(dir, hidden) {
			within = append(within, hidden)
		}
	}
	if len(within) == 0 {
		if err := allowBeneath(ruleset, dir, 0, unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil && !skippable(err) {
			return fmt.Errorf("allow reads in %s: %w", dir, err)
		}
		return nil
	}
	found, err := os.ReadDir(dir)
	if err != nil {
		if skippable(err) {
			return nil
		}
		return err
	}
	for _, entry := range found {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if err := allowReads(ruleset, filepath.Join(dir, entry.Name()), within); err != nil {
			return err
		}
	}
	return nil
}

func skippable(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ELOOP)
}

func restrictWrites(root string, write bool) error {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return fmt.Errorf("Landlock unavailable: %w", errno)
	}
	if abi < 3 {
		return fmt.Errorf("Landlock ABI %d lacks truncate protection", abi)
	}
	const writes = fileWrites
	// Only pass the original filesystem field, supported by all ABI versions.
	mask := uint64(writes)
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&mask)), unsafe.Sizeof(mask), 0)
	if errno != 0 {
		return errno
	}
	if err := allowBeneath(fd, os.DevNull, 0, unix.LANDLOCK_ACCESS_FS_WRITE_FILE|unix.LANDLOCK_ACCESS_FS_TRUNCATE); err != nil {
		return err
	}
	if write {
		if err := allowBeneath(fd, root, unix.O_DIRECTORY, writes); err != nil {
			return err
		}
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); e != 0 {
		return e
	}
	return nil
}

func allowBeneath(ruleset uintptr, path string, flags int, access uint64) error {
	parent, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW|flags, 0)
	if err != nil {
		return err
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(parent)}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, ruleset, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	if err := unix.Close(parent); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func restrictSockets() error {
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		arch = unix.AUDIT_ARCH_AARCH64
	}
	const load = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	const eq = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	const ret = unix.BPF_RET | unix.BPF_K
	deny := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	filter := []unix.SockFilter{
		{Code: load, K: 4}, {Code: eq, K: arch, Jt: 1}, deny,
		{Code: load, K: 0},
		// Reject x32 syscall numbers as well as alternate syscall tables.
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 1 << 30, Jf: 1}, deny,
	}
	for _, nr := range []uint32{unix.SYS_SOCKET, unix.SYS_CONNECT, unix.SYS_BIND, unix.SYS_IO_URING_SETUP, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD} {
		filter = append(filter, unix.SockFilter{Code: eq, K: nr, Jf: 1}, deny)
	}
	filter = append(filter, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0)
	runtime.KeepAlive(filter)
	return err
}
