//go:build unix

package workflowdb

import (
	"errors"
	"os"
)

// syncDir flushes the directory entry so a crash cannot lose the rename.
func syncDir(dir string) error {
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(dirFile.Sync(), dirFile.Close())
}
