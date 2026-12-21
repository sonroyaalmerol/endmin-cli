package storage

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"time"
)

// ErrInUse is what Remove of a Kept gives while something uses it.
var ErrInUse = errors.New("storage: in use")

// Kept is something stored that may go when room is needed.
type Kept struct {
	// At is its last change.
	At     time.Time
	Bytes  int64
	Remove func() error
}

// Shed removes the oldest until what stays holds at most limit bytes, as a
// camera records over its oldest footage. What changed after before stays. It
// returns how much the rest holds.
func Shed(items []Kept, limit int64, before time.Time) (freed Freed, held int64, err error) {
	for _, item := range items {
		held += item.Bytes
	}
	if held <= limit {
		return freed, held, nil
	}
	slices.SortFunc(items, func(a, b Kept) int { return a.At.Compare(b.At) })
	var errs []error
	for _, item := range items {
		if held <= limit || item.At.After(before) {
			break
		}
		if err := item.Remove(); err != nil {
			if !errors.Is(err, ErrInUse) {
				errs = append(errs, err)
			}
			continue
		}
		held -= item.Bytes
		freed.Removed++
		freed.Bytes += item.Bytes
	}
	return freed, held, errors.Join(errs...)
}

// DirSize is how much the files within dir hold.
func DirSize(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return gone(err)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return gone(err)
		}
		size += info.Size()
		return nil
	})
	return size, err
}
