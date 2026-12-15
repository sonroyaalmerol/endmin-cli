package settings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func (s *SessionStore) List(cwd string, all bool) ([]SessionInfo, error) {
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
	infos := make([]SessionInfo, 0, len(groups))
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
			if strings.HasSuffix(name, lockSuffix) || !strings.HasSuffix(name, journalSuffix) {
				continue
			}
			path := filepath.Join(dir, name)
			info, err := readInfo(path, entry)
			if err != nil {
				continue
			}
			if !all && info.Cwd != cwd {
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

func (s *SessionStore) Latest(cwd string) (*SessionInfo, error) {
	infos, err := s.List(cwd, false)
	if err != nil {
		return nil, err
	}
	if len(infos) == 0 {
		return nil, nil
	}
	return &infos[0], nil
}

func readInfo(path string, entry fs.DirEntry) (SessionInfo, error) {
	header, err := readHeader(path)
	if err != nil {
		return SessionInfo{}, err
	}
	stat, err := entry.Info()
	if err != nil {
		return SessionInfo{}, err
	}
	return SessionInfo{
		Path:     path,
		ID:       header.ID,
		Cwd:      header.Cwd,
		Title:    header.Title,
		Created:  header.Created,
		Modified: stat.ModTime(),
		Size:     stat.Size(),
		InUse:    journalInUse(path),
	}, nil
}

var nameMarker = []byte(`"` + recordName + `"`)

func readTitle(path, fallback string) string {
	file, err := os.Open(path)
	if err != nil {
		return fallback
	}
	reader := bufio.NewReaderSize(file, 8192)
	title := fallback
	for {
		line, readErr := reader.ReadBytes('\n')
		if bytes.Contains(line, nameMarker) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && json.Valid(trimmed) {
				var kind struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(trimmed, &kind) == nil && kind.Type == recordName {
					var record nameRecord
					if json.Unmarshal(trimmed, &record) == nil {
						title = record.Title
					}
				}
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

func readHeader(path string) (SessionHeader, error) {
	file, err := os.Open(path)
	if err != nil {
		return SessionHeader{}, err
	}
	reader := bufio.NewReaderSize(file, 8192)
	line, readErr := reader.ReadBytes('\n')
	closeErr := file.Close()
	if readErr != nil && len(line) == 0 {
		return SessionHeader{}, errors.Join(readErr, closeErr)
	}
	var record headerRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return SessionHeader{}, errors.Join(err, closeErr)
	}
	if record.Type != recordHeader || record.ID == "" {
		return SessionHeader{}, errors.Join(ErrInvalid, closeErr)
	}
	return SessionHeader{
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
	locked, err := base.IsLocked(path + lockSuffix)
	if err != nil {
		return false
	}
	return locked
}
