package sessions

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

// Tidy compresses the sessions that did not change for the time compress, and
// deletes those that did not for keep; 0 is never. One that is open stays.
func (s *Store) Tidy(ctx context.Context, now time.Time, compress, keep time.Duration) (freed storage.Freed, err error) {
	log, err := s.open()
	if err != nil {
		return freed, err
	}
	defer func() { err = errors.Join(err, log.Close()) }()
	infos, err := s.infos(log)
	if err != nil {
		return freed, err
	}
	var errs []error
	for _, info := range infos {
		if ctx.Err() != nil {
			return freed, errors.Join(append(errs, ctx.Err())...)
		}
		age := now.Sub(info.Modified)
		old := keep > 0 && age > keep
		if !old && (compress <= 0 || age <= compress) {
			continue
		}
		unlock, err := s.lockSaved(info.Path)
		if err != nil {
			if !errors.Is(err, ErrInUse) {
				errs = append(errs, err)
			}
			continue
		}
		if old {
			if err = log.Delete(pathID(info.Path)); err == nil {
				freed.Removed++
				freed.Bytes += info.Size
			}
			errs = append(errs, err, unlock(), removeIfThere(info.Path+lockSuffix))
			continue
		}
		compacted, err := log.Compact(pathID(info.Path))
		if compacted {
			freed.Compressed++
		}
		errs = append(errs, err, unlock())
	}
	return freed, errors.Join(errs...)
}

// Rotatable are the saved sessions, for storage.Shed.
func (s *Store) Rotatable() (_ []storage.Kept, err error) {
	log, err := s.open()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, log.Close()) }()
	infos, err := s.infos(log)
	if err != nil {
		return nil, err
	}
	var out []storage.Kept
	for _, info := range infos {
		out = append(out, storage.Kept{At: info.Modified, Bytes: info.Size, Remove: func() error {
			return s.remove(info)
		}})
	}
	return out, nil
}

func (s *Store) lockSaved(path string) (func() error, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	return lockJournal(path)
}

func (s *Store) remove(info Info) (err error) {
	log, err := s.open()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, log.Close()) }()
	unlock, err := s.lockSaved(info.Path)
	if errors.Is(err, ErrInUse) {
		return storage.ErrInUse
	}
	if err != nil {
		return err
	}
	return errors.Join(log.Delete(pathID(info.Path)), unlock(), removeIfThere(info.Path+lockSuffix))
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
