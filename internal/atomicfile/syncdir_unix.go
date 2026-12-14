//go:build unix

package atomicfile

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

// replaceFile atomically installs tmp at path.
func replaceFile(tmp, path string) error {
	return os.Rename(tmp, path)
}

// syncDir flushes the directory entry so a crash cannot lose the rename. Not
// every filesystem supports fsync on directories, so the errors that merely mean
// "not supported here" are tolerated.
func syncDir(dir string) error {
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
