//go:build !windows

package spec

import (
	"errors"
	"os"
)

// syncDir flushes the directory entry so a crash cannot lose the rename.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
