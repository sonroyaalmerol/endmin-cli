//go:build unix

package base

import (
	"errors"
	"os"
	"syscall"
)

// chmodFile applies perm to the temporary file before it becomes visible under
// the final name.
func chmodFile(f *os.File, perm os.FileMode) error {
	return f.Chmod(perm)
}

// ReplaceFile atomically installs tmp at path.
func ReplaceFile(tmp, path string) error {
	return os.Rename(tmp, path)
}

// SyncDir flushes the directory entry so a crash cannot lose the rename. Not
// every filesystem supports fsync on directories, so the errors that merely mean
// "not supported here" are tolerated.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.ENOTSUP) || errors.Is(syncErr, syscall.EBADF) {
		syncErr = nil
	}
	return errors.Join(syncErr, d.Close())
}

var ErrLocked = errors.New("filelock: locked")

func LockFile(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(flock(f, syscall.LOCK_UN), f.Close())
	}, nil
}

func TryLockFile(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(ErrLocked, f.Close())
		}
		return nil, errors.Join(err, f.Close())
	}
	return func() error {
		return errors.Join(flock(f, syscall.LOCK_UN), f.Close())
	}, nil
}

// IsLocked reports whether another handle currently holds the lock at path.
// The file is opened read-only and never created: a missing lock file means
// nothing holds it, so callers can probe state without leaving artifacts
// behind. The probe is a non-blocking shared lock (LOCK_SH|LOCK_NB), which lets
// concurrent probes run side by side instead of contending with one another
// while still failing against an exclusive (LOCK_EX) holder. The probe releases
// immediately, so a holder that appears between the probe and a later TryLock is
// still caught by TryLock itself.
func IsLocked(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, f.Close()
		}
		return false, errors.Join(err, f.Close())
	}
	return false, errors.Join(flock(f, syscall.LOCK_UN), f.Close())
}

func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// openDBFile opens the database file read-write, creating it if needed. POSIX has
// no sharing modes, so a plain open already lets other processes read and
// replace the file concurrently.
func openDBFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}

// installFile replaces the database file with the freshly built tmp file. A
// rename is atomic on POSIX and open handles keep pointing at the old inode, so
// readers never observe a partial file.
func (db *DB) installFile(tmp string) error {
	return os.Rename(tmp, db.path)
}

// sweepStale is a no-op: POSIX installs never rotate the database aside, so there
// are no stale ".old" files to remove.
func (db *DB) sweepStale() error {
	return nil
}
