//go:build !windows

package agyinstall

// isWindowsOSLockError reports whether err is a Windows sharing or locking
// violation. Off Windows the syscall errors cannot occur, so the updater never
// waits for a lock to clear.
func isWindowsOSLockError(error) bool {
	return false
}
