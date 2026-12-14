//go:build windows

package atomicfile

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// replaceRetryDelay is the pause between attempts when a virus scanner or
	// indexer holds a transient handle on the destination.
	replaceRetryDelay = 10 * time.Millisecond
	// replaceAttempts bounds the retry loop so a permanently locked file still
	// fails in bounded time.
	replaceAttempts = 20
)

// chmodFile is a no-op on Windows: the filesystem has no POSIX permission bits
// and os.File.Chmod only toggles the read-only attribute.
func chmodFile(*os.File, os.FileMode) error {
	return nil
}

// syncDir is a no-op on Windows: directories cannot be fsynced and NTFS
// metadata updates are journaled by the operating system.
func syncDir(string) error {
	return nil
}

// replaceFile installs tmp at path, replacing an existing file. MoveFileEx with
// MOVEFILE_REPLACE_EXISTING is the Windows equivalent of rename(2); the write
// through flag flushes the change to disk before returning. Transient sharing
// violations (antivirus, search indexer) are retried with a short backoff.
func replaceFile(tmp, path string) error {
	src, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	err = moveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	for attempt := 0; attempt < replaceAttempts && isTransientRenameError(err); attempt++ {
		timer := time.NewTimer(replaceRetryDelay)
		<-timer.C
		timer.Stop()
		err = moveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	}
	return err
}

func moveFileEx(src, dst *uint16, flags uint32) error {
	return windows.MoveFileEx(src, dst, flags)
}

// isTransientRenameError reports whether the failure is one that commonly clears
// on its own when another process closes its handle.
func isTransientRenameError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
