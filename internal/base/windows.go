//go:build windows

package base

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

// SyncDir is a no-op on Windows: directories cannot be fsynced and NTFS
// metadata updates are journaled by the operating system.
func SyncDir(string) error {
	return nil
}

// ReplaceFile installs tmp at path, replacing an existing file. MoveFileEx with
// MOVEFILE_REPLACE_EXISTING is the Windows equivalent of rename(2); the write
// through flag flushes the change to disk before returning. Transient sharing
// violations (antivirus, search indexer) are retried with a short backoff.
func ReplaceFile(tmp, path string) error {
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
		windows.SleepEx(uint32(replaceRetryDelay/time.Millisecond), false)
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

var ErrLocked = errors.New("filelock: locked")

func LockFile(path string) (func() error, error) {
	return lockFile(path, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

func TryLockFile(path string) (func() error, error) {
	return lockFile(path, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
}

func lockFile(path string, flags uint32) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockRange(f, flags); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, errors.Join(ErrLocked, f.Close())
		}
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(unlockRange(f), f.Close())
	}, nil
}

// IsLocked reports whether another handle currently holds the lock at path.
// The file is opened read-only and never created, so a probe leaves no
// artifacts behind. LockFileEx byte-range locks belong to the handle rather
// than the process, so a shared probe on a fresh handle still contends with the
// exclusive lock a holder keeps on its own handle. The probe releases
// immediately, so a holder that appears between the probe and a later TryLock
// is still caught by TryLock itself.
func IsLocked(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	// A shared lock is enough to detect an exclusive holder and needs no write
	// access, so it works with a read-only probe handle.
	if err := lockRange(f, windows.LOCKFILE_FAIL_IMMEDIATELY); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return true, f.Close()
		}
		return false, errors.Join(err, f.Close())
	}
	return false, errors.Join(unlockRange(f), f.Close())
}

func lockRange(f *os.File, flags uint32) error {
	overlapped := new(windows.Overlapped)
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, overlapped)
}

func unlockRange(f *os.File) error {
	overlapped := new(windows.Overlapped)
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, overlapped)
}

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
		if err := ReplaceFile(db.path, old); err != nil {
			return err
		}
		defer func() {
			if rmErr := removeFile(old); rmErr != nil {
				return
			}
		}()
	}
	return ReplaceFile(tmp, db.path)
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
