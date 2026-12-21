// Package sessions stores, lists and repairs conversation journals.
package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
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
	channelBuffer = 1024
	listLimit     = 500
	lockSuffix    = ".lock"
	journalSuffix = ".jsonl"
	dirPrefix     = "--"
	dirSeparator  = "-"
)

var (
	ErrInUse   = fmt.Errorf("session: journal is open in another process: %w", fileio.ErrLocked)
	ErrInvalid = errors.New("session: invalid journal")
	ErrNoDir   = errors.New("session: store directory is required")
)

var dirNameReplacer = strings.NewReplacer("/", dirSeparator, `\`, dirSeparator, ":", "")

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

func (s *Store) List(cwd string, all bool) ([]Info, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return nil, ErrNoDir
	}
	groups, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	infos := make([]Info, 0, len(groups))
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
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !isJournal(name) {
				continue
			}
			path := filepath.Join(dir, name)
			info, err := readInfo(path, entry)
			if err != nil {
				continue
			}
			if !all && !SameFolder(info.Cwd, cwd) {
				continue
			}
			info.Title = readTitle(path, info.Title)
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

func readInfo(path string, entry fs.DirEntry) (Info, error) {
	header, err := readHeader(path)
	if err != nil {
		return Info{}, err
	}
	stat, err := entry.Info()
	if err != nil {
		return Info{}, err
	}
	return Info{
		Path:     path,
		ID:       header.ID,
		Cwd:      header.Cwd,
		Title:    header.Title,
		Created:  header.Created,
		Modified: stat.ModTime(),
		Size:     stat.Size(),
		InUse:    journalInUse(strings.TrimSuffix(path, storage.Suffix)),
	}, nil
}

var nameMarker = []byte(`"` + recordName + `"`)

func readTitle(path, fallback string) string {
	file, err := storage.Open(path)
	if err != nil {
		return fallback
	}
	if len(file.Note) > 0 {
		if err := file.Close(); err != nil {
			return fallback
		}
		return string(file.Note)
	}
	reader := bufio.NewReaderSize(file, 8192)
	title := fallback
	for {
		line, readErr := reader.ReadBytes('\n')
		if bytes.Contains(line, nameMarker) {
			var record nameRecord
			if json.Unmarshal(line, &record) == nil && record.Type == recordName {
				title = record.Title
			}

		}
		if readErr != nil {
			break
		}
	}
	if err := file.Close(); err != nil {
		return fallback
	}
	return title
}

func readHeader(path string) (Header, error) {
	file, err := storage.Open(path)
	if err != nil {
		return Header{}, err
	}
	reader := bufio.NewReaderSize(file, 8192)
	line, readErr := reader.ReadBytes('\n')
	closeErr := file.Close()
	if readErr != nil && len(line) == 0 {
		return Header{}, errors.Join(readErr, closeErr)
	}
	var record headerRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return Header{}, errors.Join(err, closeErr)
	}
	if record.Type != recordHeader || record.ID == "" {
		return Header{}, errors.Join(ErrInvalid, closeErr)
	}
	return Header{
		Version: record.Version,
		ID:      record.ID,
		Created: record.Created,
		Cwd:     record.Cwd,
		AddDirs: record.AddDirs,
		Title:   record.Title,
	}, closeErr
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
