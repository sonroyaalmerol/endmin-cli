package settings

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/housekeep"
)

// Tidy compresses the sessions that did not change for the time compress, and
// deletes those that did not for keep; 0 is never. One that is open stays.
func (s *SessionStore) Tidy(ctx context.Context, now time.Time, compress, keep time.Duration) (housekeep.Freed, error) {
	var (
		freed housekeep.Freed
		errs  []error
	)
	paths, err := s.journals()
	if err != nil {
		return freed, err
	}
	for _, path := range paths {
		if ctx.Err() != nil {
			return freed, errors.Join(append(errs, ctx.Err())...)
		}
		plain := strings.TrimSuffix(path, housekeep.Suffix)
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		age := now.Sub(info.ModTime())
		old := keep > 0 && age > keep
		if !old && (compress <= 0 || age <= compress || housekeep.Compressed(path)) {
			continue
		}
		unlock, err := lockJournal(plain)
		if err != nil {
			if !errors.Is(err, ErrSessionInUse) {
				errs = append(errs, err)
			}
			continue
		}
		if old {
			if err = os.Remove(path); err == nil {
				freed.Removed++
				freed.Bytes += info.Size()
			}
		} else {
			var size int64
			if size, err = housekeep.Compress(path, []byte(readTitle(path, ""))); err == nil {
				freed.Compressed++
				freed.Bytes += info.Size() - size
			}
		}
		errs = append(errs, err, unlock())
		if old {
			errs = append(errs, removeIfThere(plain+lockSuffix))
		}
	}
	return freed, errors.Join(errs...)
}

// journals are the paths of all saved sessions, compressed or not.
func (s *SessionStore) journals() ([]string, error) {
	groups, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var paths []string
	for _, group := range groups {
		if !group.IsDir() {
			continue
		}
		dir := filepath.Join(s.Dir, group.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() && isJournal(entry.Name()) {
				paths = append(paths, filepath.Join(dir, entry.Name()))
			}
		}
	}
	return paths, nil
}

func isJournal(name string) bool {
	return strings.HasSuffix(strings.TrimSuffix(name, housekeep.Suffix), journalSuffix)
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// unpackJournal makes the plain journal at path be there when only a
// compressed one is. The caller holds its lock. With both, the plain one is
// the original: compressing it was cut short.
func unpackJournal(path string) error {
	packed := path + housekeep.Suffix
	if _, err := os.Stat(packed); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return removeIfThere(packed)
	}
	_, err := housekeep.Unpack(packed)
	return err
}
