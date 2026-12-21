//go:build !unix && !windows

package scratch

import (
	"errors"
	"io/fs"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const ownerLocksSupported = false

func closeAndRemove(path string, lock *os.File) error {
	removeErr := fileio.RemoveAll(path)
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(removeErr, closeErr)
}

func scratchLockFile(*os.File) (bool, error) {
	return true, nil
}

func private(fs.FileInfo) bool { return true }
