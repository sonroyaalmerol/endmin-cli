//go:build unix

package scratch

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const ownerLocksSupported = true

func closeAndRemove(path string, lock *os.File) error {
	removeErr := fileio.RemoveAll(path)
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(removeErr, closeErr)
}

func scratchLockFile(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN):
			return false, nil
		default:
			return false, err
		}
	}
}

func restrict(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s", errNotPrivate, path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return os.Chmod(path, 0o700)
	}
	return nil
}
