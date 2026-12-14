//go:build windows

package agyinstall

import (
	"errors"

	"golang.org/x/sys/windows"
)

// isWindowsOSLockError reports whether err is the Windows error a running agy
// raises when `agy update` tries to replace the binary it already has open.
// Antivirus scanners and the search indexer produce the same errors on a
// transient handle, which is why callers retry instead of giving up.
func isWindowsOSLockError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
