//go:build windows

package scratch

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/windows"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const ownerLocksSupported = true

func closeAndRemove(path string, lock *os.File) error {
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(closeErr, fileio.RemoveAll(path))
}

// lockFile takes a non-blocking exclusive byte-range lock on the first byte of
// the owner lock file. Byte-range locks belong to the handle, so a second
// process gets ERROR_LOCK_VIOLATION instead of a shared lock and Sweep can tell
// a live owner from a stale directory.
func scratchLockFile(f *os.File) (bool, error) {
	overlapped := new(windows.Overlapped)
	err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, overlapped,
	)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return false, nil
	default:
		return false, err
	}
}

func private(fs.FileInfo) bool { return true }
