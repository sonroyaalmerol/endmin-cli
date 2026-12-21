package workflow

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
)

// retiredBuckets held the knowledge map that memory replaced.
var retiredBuckets = []string{"kvec", "kchunk", "kedge", "kentity"}

// Tidy frees what older versions left in the store and deletes the runs that
// did not change since before; the zero time keeps all. It returns how many.
func (s Store) Tidy(before time.Time) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	if err := s.db.DropBuckets(retiredBuckets...); err != nil {
		return 0, err
	}
	if before.IsZero() {
		return 0, s.tidyLocks()
	}
	changed := map[string]time.Time{}
	err := s.db.View(func(tx *kv.Tx) error {
		return tx.Scan(VFSBucket, "runs/", func(key string, value []byte) error {
			id, _, nested := strings.Cut(strings.TrimPrefix(key, "runs/"), "/")
			if !nested || !ValidRunID(id) {
				return nil
			}
			if len(value) < valueHeader {
				return ErrVFSCorrupt
			}
			at := time.Unix(0, int64(binary.BigEndian.Uint64(value[4:valueHeader])))
			if at.After(changed[id]) {
				changed[id] = at
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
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
