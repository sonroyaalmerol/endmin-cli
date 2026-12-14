//go:build !unix && !windows

package scratch

import (
	"errors"
	"os"
)

const ownerLocksSupported = false

func closeAndRemove(path string, lock *os.File) error {
	removeErr := removeAll(path)
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(removeErr, closeErr)
}

func lockFile(*os.File) (bool, error) {
	return true, nil
}
