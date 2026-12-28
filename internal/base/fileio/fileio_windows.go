//go:build windows

package fileio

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

// SyncDir is a no-op on Windows: directories cannot be fsynced and NTFS
// metadata updates are journaled by the operating system.
func SyncDir(string) error {
	return nil
}

// Replace installs tmp at path, replacing an existing file. MoveFileEx with
// MOVEFILE_REPLACE_EXISTING is the Windows equivalent of rename(2); the write
// through flag flushes the change to disk before returning. Transient sharing
// violations (antivirus, search indexer) are retried with a short backoff.
func Replace(tmp, path string) error {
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

// ReadFile reads a file that Replace may be replacing at the same moment.
func ReadFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	for attempt := 0; attempt < replaceAttempts && isTransientRenameError(err); attempt++ {
		windows.SleepEx(uint32(replaceRetryDelay/time.Millisecond), false)
		data, err = os.ReadFile(path)
	}
	return data, err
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

func Lock(path string) (func() error, error) {
	return lockFile(path, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

func TryLock(path string) (func() error, error) {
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
