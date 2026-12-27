package workflow

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

func (s Store) Tidy(before time.Time) (int, error) {
	if err := s.writable(); err != nil {
		return 0, err
	}
	if before.IsZero() {
		return 0, s.tidyLocks()
	}
	rows, err := s.FS.under(runsDir)
	if err != nil {
		return 0, err
	}
	changed := map[string]time.Time{}
	for _, row := range rows {
		id, _, nested := strings.Cut(strings.TrimPrefix(row.path, runsDir+"/"), "/")
		if nested && ValidRunID(id) && row.mtime.After(changed[id]) {
			changed[id] = row.mtime
		}
	}
	removed := 0
	for id, at := range changed {
		if !at.Before(before) {
			continue
		}
		if err := s.Remove(s.RunDir(id)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return removed, err
		}
		removed++
	}
	return removed, s.tidyLocks()
}

// tidyLocks removes the lock files of runs that are gone.
func (s Store) tidyLocks() error {
	dir := filepath.Join(s.AgentDir, locksDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		id, _, ok := strings.Cut(entry.Name(), ".")
		if !ok || !ValidRunID(id) {
			continue
		}
		if _, err := s.Stat(s.RunDir(id)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		unlock, err := fileio.TryLock(path)
		if errors.Is(err, fileio.ErrLocked) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, unlock(), os.Remove(path))
	}
	return errors.Join(errs...)
}
