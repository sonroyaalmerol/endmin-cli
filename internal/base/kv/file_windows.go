//go:build windows

package kv

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"golang.org/x/sys/windows"
)

// openDBFile opens the database file permitting other processes to read it and
// to delete or replace it while this handle stays open. Without
// FILE_SHARE_DELETE every concurrent reader would pin the file and compaction
// could never rotate it.
func openDBFile(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func openDBFileReadOnly(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// installFile replaces the database file with the freshly built tmp file.
// Windows cannot rename over a file that is open, so the live handle is closed
// first, the current database is rotated to a unique ".old" name, and the tmp
// file takes the real name. The rotated file is removed best-effort; a crash in
// between leaves it for sweepStale. Concurrent readers opened the old file with
// FILE_SHARE_DELETE, so they keep working and db.fresh detects the replacement
// with os.SameFile.
func (db *DB) installFile(tmp string) error {
	if db.file != nil {
		if err := db.file.Close(); err != nil {
			return err
		}
		db.file = nil
	}
	old := db.path + "." + strconv.Itoa(os.Getpid()) + "." + strconv.FormatInt(time.Now().UnixNano(), 36) + ".old"
	if _, err := os.Lstat(db.path); err == nil {
		if err := fileio.Replace(db.path, old); err != nil {
			return err
		}
		defer func() {
			if rmErr := removeFile(old); rmErr != nil {
				return
			}
		}()
	}
	return fileio.Replace(tmp, db.path)
}

// sweepStale removes ".old" files left behind by a crash between rotation and
// cleanup. Callers hold the cross-process lock, so no live rotation is racing.
func (db *DB) sweepStale() error {
	matches, globErr := filepath.Glob(db.path + ".*.old")
	if globErr != nil {
		return nil
	}
	var errs error
	for _, match := range matches {
		errs = errors.Join(errs, removeFile(match))
	}
	return errs
}
