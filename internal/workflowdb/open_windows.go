//go:build windows

package workflowdb

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// replaceRetryDelay is the pause between attempts when a virus scanner or the
	// search indexer holds a transient handle on the database file.
	replaceRetryDelay = 10 * time.Millisecond
	// replaceAttempts bounds the retry loop so a permanently locked file still
	// fails in bounded time.
	replaceAttempts = 20
)

// openDBFile opens the database file permitting other processes to read it and
// to delete or replace it while this handle stays open. Without
// FILE_SHARE_DELETE every concurrent reader would pin the file and compaction
// could never rotate it.
func openDBFile(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

// installFile replaces the database file with the freshly built tmp file.
// Windows cannot rename over a file that is open, so the live handle is closed
// first, the current database is rotated to a unique ".old" name, and the tmp
// file takes the real name. The rotated file is removed best-effort; a crash in
// between leaves it for sweepStale. Concurrent readers opened the old file with
// FILE_SHARE_DELETE, so they keep working and db.fresh detects the replacement
// with os.SameFile.
func (db *DB) installFile(tmp string) error {
	if db.file != nil {
		if err := db.file.Close(); err != nil {
			return err
		}
		db.file = nil
	}
	old := db.path + "." + strconv.Itoa(os.Getpid()) + "." + strconv.FormatInt(time.Now().UnixNano(), 36) + ".old"
	if _, err := os.Lstat(db.path); err == nil {
		if err := replacePath(db.path, old); err != nil {
			return err
		}
		defer func() {
			if rmErr := removeFile(old); rmErr != nil {
				return
			}
		}()
	}
	return replacePath(tmp, db.path)
}

// replacePath installs src at dst, replacing a destination that already exists
// and retrying transient sharing violations.
func replacePath(src, dst string) error {
	srcPtr, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING)
	err = windows.MoveFileEx(srcPtr, dstPtr, flags)
	for attempt := 0; attempt < replaceAttempts && isTransientRenameError(err); attempt++ {
		windows.SleepEx(uint32(replaceRetryDelay/time.Millisecond), false)
		err = windows.MoveFileEx(srcPtr, dstPtr, flags)
	}
	return err
}

// isTransientRenameError reports whether the failure commonly clears on its own
// once another process closes its handle.
func isTransientRenameError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

// sweepStale removes ".old" files left behind by a crash between rotation and
// cleanup. Callers hold the cross-process lock, so no live rotation is racing.
func (db *DB) sweepStale() error {
	matches, globErr := filepath.Glob(db.path + ".*.old")
	if globErr != nil {
		return nil
	}
	var errs error
	for _, match := range matches {
		errs = errors.Join(errs, removeFile(match))
	}
	return errs
}
