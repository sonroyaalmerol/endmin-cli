//go:build windows

package base

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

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
