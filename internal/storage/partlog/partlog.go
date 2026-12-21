// Package partlog keeps records the way VictoriaLogs does: a partition for
// each day, whose records are first appended to a plain file and, once the day
// is over, sealed in an immutable part. A part has the records of each stream
// together, in compressed blocks, and an index of the blocks at its end, so a
// read unpacks only those it needs. Nothing stays in memory between calls, and
// old records go with the file of their day.
package partlog

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	freshSuffix   = ".jsonl"
	sealingSuffix = ".sealing"
	mergedSuffix  = ".merged"
	partSuffix    = ".part"
	day           = 24 * time.Hour
	// lateness is how long after its day a record may still arrive.
	lateness = time.Hour
)

// Log is a directory of partitions. Processes may share one.
type Log struct {
	dir string
	key func(line []byte) (stream string, at time.Time)
}

// New is the log in dir; key is the stream and the time of a record.
func New(dir string, key func(line []byte) (stream string, at time.Time)) Log {
	return Log{dir: dir, key: key}
}

// Query selects records; its zero value selects all.
type Query struct {
	Stream string
	Since  time.Time
}

func (l Log) path(name, suffix string) string { return filepath.Join(l.dir, name+suffix) }

// Append adds records of the day of at, each a line, with one write, so that
// those of several processes do not mix.
func (l Log) Append(at time.Time, lines []byte) error {
	return appendFile(l.path(at.UTC().Format(time.DateOnly), freshSuffix), lines)
}

func appendFile(path string, data []byte) (err error) {
	const flags = os.O_APPEND | os.O_CREATE | os.O_WRONLY
	file, err := os.OpenFile(path, flags, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		file, err = os.OpenFile(path, flags, 0o600)
	}
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, file.Close)
	_, err = file.Write(data)
	return err
}

// days runs visit on each day that has records, oldest first, while no other
// process seals or prunes.
func (l Log) days(visit func(name string, start time.Time) error) (err error) {
	if _, err := os.Stat(l.dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	unlock, err := fileio.Lock(l.dir + ".lock")
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry.Name(), ".")
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		start, err := time.Parse(time.DateOnly, name)
		if err != nil {
			continue
		}
		if err := visit(name, start); err != nil {
			return err
		}
	}
	return nil
}

// Read hands each the selected records, day by day; within a part they are in
// order for their stream only. A line is valid until each returns.
func (l Log) Read(q Query, each func(line []byte) error) error {
	return l.days(func(name string, start time.Time) error {
		if !start.Add(day).After(q.Since) {
			return nil
		}
		sealed, err := readPart(l.path(name, partSuffix), q, l.selected(q, each))
		if err != nil {
			return err
		}
		if id, err := sourceID(l.path(name, sealingSuffix)); err != nil {
			return err
		} else if id != "" && id != sealed {
			if err := eachLine(l.path(name, sealingSuffix), l.selected(q, each)); err != nil {
				return err
			}
		}
		return eachLine(l.path(name, freshSuffix), l.selected(q, each))
	})
}

func (l Log) selected(q Query, each func([]byte) error) func([]byte) error {
	if q == (Query{}) {
		return each
	}
	needle := []byte(q.Stream)
	return func(line []byte) error {
		if !bytes.Contains(line, needle) {
			return nil
		}
		stream, at := l.key(line)
		if q.Stream != "" && stream != q.Stream || at.Before(q.Since) {
			return nil
		}
		return each(line)
	}
}

func eachLine(path string, each func(line []byte) error) (err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, file.Close)
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, math.MaxInt)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		if err := each(lines.Bytes()); err != nil {
			return err
		}
	}
	return lines.Err()
}

// Prune drops the days that ended before before, and is how many records they
// had.
func (l Log) Prune(before time.Time) (int, error) {
	removed := 0
	err := l.days(func(name string, start time.Time) error {
		if start.Add(day).After(before) {
			return nil
		}
		index, _, err := readIndex(l.path(name, partSuffix))
		if err != nil {
			return err
		}
		for _, b := range index.Blocks {
			removed += b.Rows
		}
		count := func([]byte) error { removed++; return nil }
		if err := errors.Join(eachLine(l.path(name, sealingSuffix), count), eachLine(l.path(name, freshSuffix), count)); err != nil {
			return err
		}
		return removeAll(l.path(name, partSuffix), l.path(name, sealingSuffix), l.path(name, mergedSuffix), l.path(name, freshSuffix))
	})
	return removed, err
}

func removeAll(paths ...string) error {
	var errs []error
	for _, path := range paths {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Seal turns the days that are over into parts.
func (l Log) Seal(now time.Time) error {
	return l.days(func(name string, start time.Time) error {
		if start.Add(day + lateness).After(now) {
			return nil
		}
		// What an earlier call was cut off at comes first.
		for {
			if id, err := sourceID(l.path(name, sealingSuffix)); err != nil {
				return err
			} else if id != "" {
				if err := l.seal(name, id); err != nil {
					return err
				}
			}
			err := os.Rename(l.path(name, freshSuffix), l.path(name, sealingSuffix))
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
}

// seal puts the records set aside as id in the day's part. The part names what
// it was made of, so that a crash before the last step doubles nothing.
func (l Log) seal(name, id string) error {
	part, sealing, merged := l.path(name, partSuffix), l.path(name, sealingSuffix), l.path(name, mergedSuffix)
	index, found, err := readIndex(part)
	if err != nil {
		return err
	}
	if found && index.Source == id {
		return removeAll(sealing)
	}
	from := sealing
	if found {
		if err := merge(merged, part, sealing); err != nil {
			return errors.Join(err, removeAll(merged))
		}
		from = merged
	}
	if err := l.writePart(part, from, id); err != nil {
		return err
	}
	return removeAll(sealing, merged)
}

func merge(path, part, more string) (err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, file.Close)
	out := bufio.NewWriter(file)
	add := func(line []byte) error {
		if _, err := out.Write(line); err != nil {
			return err
		}
		return out.WriteByte('\n')
	}
	if _, err := readPart(part, Query{}, add); err != nil {
		return err
	}
	if err := eachLine(more, add); err != nil {
		return err
	}
	return out.Flush()
}
