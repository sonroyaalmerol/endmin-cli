package fileio

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// RemoveAll removes path like os.RemoveAll, also when directories within are
// read-only, as those of a Go module cache are.
func RemoveAll(path string) error {
	first := os.RemoveAll(path)
	if first == nil {
		return nil
	}
	chmodErr := chmodDirs(path)
	retry := os.RemoveAll(path)
	if retry == nil {
		return nil
	}
	return errors.Join(first, chmodErr, retry)
}

func chmodDirs(root string) error {
	var errs []error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if chmodErr := os.Chmod(path, 0o700); chmodErr != nil {
				errs = append(errs, err)
			}
			return nil
		}
		if entry.IsDir() {
			if chmodErr := os.Chmod(path, 0o700); chmodErr != nil {
				errs = append(errs, chmodErr)
			}
		}
		return nil
	})
	return errors.Join(append([]error{walkErr}, errs...)...)
}
