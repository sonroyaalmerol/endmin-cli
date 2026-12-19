// Package fileio writes files so that readers never see half of one: atomic
// writes and replaces, private permissions and locks shared between processes.
package fileio

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteAtomic installs data at path through a synced temporary file and
// renames it into place. internal/spec's writeAtomic mirrors it because spec
// keeps to the standard library.
func WriteAtomic(path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	f, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	stagingPath := f.Name()
	defer func() {
		if err != nil && stagingPath != "" {
			err = errors.Join(err, os.Remove(stagingPath))
		}
	}()
	if _, err = f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = chmodFile(f, perm); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = Replace(stagingPath, path); err != nil {
		return err
	}
	stagingPath = ""
	if err = SyncDir(dir); err != nil {
		return err
	}
	return nil
}

// IsBinary reports whether sample has a NUL byte in its first 8 KiB.
func IsBinary(sample []byte) bool {
	if len(sample) > 8<<10 {
		sample = sample[:8<<10]
	}
	return bytes.IndexByte(sample, 0) >= 0
}
