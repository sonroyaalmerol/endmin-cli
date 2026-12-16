// Package housekeep keeps the files the harness writes from piling up: it
// compresses those that are done with and deletes the old ones.
package housekeep

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Rule is what happens to the files of one directory, by their last change.
type Rule struct {
	Dir string
	// Pattern selects files by name, as filepath.Match does, compressed or not.
	Pattern string
	// Compress and Keep are the ages to compress and to delete at; 0 is never.
	Compress time.Duration
	Keep     time.Duration
}

// Freed is what a sweep did.
type Freed struct {
	Removed    int
	Compressed int
	Bytes      int64
}

func (f *Freed) Add(other Freed) {
	f.Removed += other.Removed
	f.Compressed += other.Compressed
	f.Bytes += other.Bytes
}

// Sweep applies rules. A file it cannot handle does not stop the others.
func Sweep(ctx context.Context, now time.Time, rules ...Rule) (Freed, error) {
	var (
		freed Freed
		errs  []error
	)
	for _, rule := range rules {
		entries, err := os.ReadDir(rule.Dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return freed, errors.Join(append(errs, ctx.Err())...)
			}
			if err := rule.apply(now, entry, &freed); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return freed, errors.Join(errs...)
}

func (r Rule) apply(now time.Time, entry fs.DirEntry, freed *Freed) error {
	name := entry.Name()
	if !entry.Type().IsRegular() {
		return nil
	}
	if match, err := filepath.Match(r.Pattern, strings.TrimSuffix(name, Suffix)); err != nil || !match {
		return err
	}
	info, err := entry.Info()
	if err != nil {
		return gone(err)
	}
	path, age := filepath.Join(r.Dir, name), now.Sub(info.ModTime())
	switch {
	case r.Keep > 0 && age > r.Keep:
		if err := os.Remove(path); err != nil {
			return gone(err)
		}
		freed.Removed++
		freed.Bytes += info.Size()
	case r.Compress > 0 && age > r.Compress && !Compressed(name):
		size, err := Compress(path, nil)
		if errors.Is(err, ErrChanged) {
			return nil
		}
		if err != nil {
			return gone(err)
		}
		freed.Compressed++
		freed.Bytes += info.Size() - size
	}
	return nil
}

// gone is err unless another process was there first.
func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Rotate sets the log at path aside once it is larger than limit, as
// name-TIME.ext beside it, where a Rule finds it.
func Rotate(path string, limit int64, now time.Time) error {
	info, err := os.Stat(path)
	if err != nil {
		return gone(err)
	}
	if info.Size() <= limit {
		return nil
	}
	ext := filepath.Ext(path)
	return os.Rename(path, strings.TrimSuffix(path, ext)+"-"+now.UTC().Format("20060102T150405")+ext)
}
