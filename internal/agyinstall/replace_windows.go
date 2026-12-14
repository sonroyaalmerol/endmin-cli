//go:build windows

package agyinstall

import (
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// replaceRetryDelay is the pause between attempts when a virus scanner or
	// the search indexer holds a transient handle on the destination.
	replaceRetryDelay = 10 * time.Millisecond
	// replaceAttempts bounds the retry loop so a permanently locked file still
	// fails in bounded time.
	replaceAttempts = 20
)

// replaceBinary installs tmp at dest, replacing an existing binary. MoveFileEx
// with MOVEFILE_REPLACE_EXISTING is the Windows equivalent of rename(2); the
// write-through flag flushes the change to disk before returning. Transient
// sharing violations are retried with a short fixed backoff.
func replaceBinary(tmp, dest string) error {
	src, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(dest)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	for attempt := 0; attempt < replaceAttempts && isTransientReplaceError(err); attempt++ {
		timer := time.NewTimer(replaceRetryDelay)
		<-timer.C
		timer.Stop()
		err = windows.MoveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	}
	return err
}

// isTransientReplaceError reports whether the failure is one that commonly
// clears on its own when another process closes its handle.
func isTransientReplaceError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
