// Package sessions stores, lists and repairs conversation journals.
package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

const (
	recordHeader     = "header"
	recordBlock      = "block"
	recordCheckpoint = "checkpoint"
	recordTurn       = "turn"
	recordClose      = "close"
	recordName       = "name"

	turnStart = "start"
	turnEnd   = "end"

	headerVersion = 1
	titleLimit    = 120
	listLimit     = 500
	lockSuffix    = ".lock"
	family        = "sessions"
)

var (
	ErrInUse   = fmt.Errorf("session: journal is open in another process: %w", fileio.ErrLocked)
	ErrInvalid = errors.New("session: invalid journal")
	ErrNoDir   = errors.New("session: store directory is required")
)

type Header struct {
	Version int       `json:"v"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Title   string    `json:"title,omitempty"`
}

type Log struct {
	Header      Header
	Blocks      []json.RawMessage
	Checkpoint  json.RawMessage
	Interrupted bool
	Clean       bool
}

type Info struct {
	Path     string
	ID       string
	Cwd      string
	Title    string
	Created  time.Time
	Modified time.Time
	Size     int64
	InUse    bool
}

type Store struct {
	Dir string
	Now func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func streamID(id string) stream.ID {
	return stream.ID{Family: family, Key: id}
}

func pathID(path string) stream.ID {
	return streamID(filepath.Base(path))
}

func (s *Store) open() (*stream.Log, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return nil, ErrNoDir
	}
	log, err := stream.Open(filepath.Dir(filepath.Clean(s.Dir)))
	if err != nil {
		return nil, err
	}
	if err := importJournals(log, s.Dir); err != nil {
		return nil, errors.Join(err, log.Close())
	}
	return log, nil
}

// SameFolder matches a saved working directory even when a different
// symlink now leads to it. Keep exact matches for paths currently offline.
func SameFolder(a, b string) bool {
	if a == b {
		return true
	}
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	x, err := os.Stat(a)
	if err != nil || !x.IsDir() {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func (s *Store) infos(log *stream.Log) ([]Info, error) {
	entries, err := log.List(family)
	if err != nil {
		return nil, err
	}
	infos := make([]Info, 0, len(entries))
	for _, entry := range entries {
		var header Header
		if json.Unmarshal(entry.Meta, &header) != nil || header.ID == "" {
			continue
		}
		infos = append(infos, Info{
			Path:     filepath.Join(s.Dir, entry.Key),
			ID:       header.ID,
			Cwd:      header.Cwd,
			Title:    header.Title,
			Created:  header.Created,
			Modified: entry.Modified,
			Size:     entry.Size,
		})
	}
	return infos, nil
}

func (s *Store) List(cwd string, all bool) (_ []Info, err error) {
	log, err := s.open()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, log.Close()) }()
	saved, err := s.infos(log)
	if err != nil {
		return nil, err
	}
	infos := saved[:0]
	for _, info := range saved {
		if all || SameFolder(info.Cwd, cwd) {
			info.InUse = journalInUse(info.Path)
			infos = append(infos, info)
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].Modified.Equal(infos[j].Modified) {
			return infos[i].Modified.After(infos[j].Modified)
		}
		return infos[i].Path < infos[j].Path
	})
	if len(infos) > listLimit {
		infos = infos[:listLimit]
	}
	return infos, nil
}

func (s *Store) Latest(cwd string) (*Info, error) {
	infos, err := s.List(cwd, false)
	if err != nil {
		return nil, err
	}
	if len(infos) == 0 {
		return nil, nil
	}
	return &infos[0], nil
}

// journalInUse reports whether another handle holds the journal's lock. It
// asks filelock.IsLocked for a non-blocking shared probe, so concurrent listings
// do not contend with one another, the probe never creates the lock file (so
// listing a directory of journals leaves no .lock artifacts behind) and it never
// takes the exclusive lock it is asking about. This is only advisory: Store.Open
// takes filelock.TryLock itself and stays the authoritative exclusive check, so
// a concurrent open between this probe and a later Open is still caught there.
func journalInUse(path string) bool {
	locked, err := fileio.IsLocked(path + lockSuffix)
	if err != nil {
		return false
	}
	return locked
}
