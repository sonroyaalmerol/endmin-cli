package lsp

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

const maxSources = 20000

const (
	fileCreated = 1
	fileChanged = 2
	fileDeleted = 3
)

type stamp struct {
	size     int64
	modified time.Time
}

type sources struct {
	files    map[string]stamp
	complete bool
}

func WatchSources(root string) (func() bool, error) {
	before, err := scan(root)
	if err != nil {
		return nil, err
	}
	if !before.complete {
		return nil, errors.New("too many sources to validate a rename preview")
	}
	return func() bool {
		now, err := scan(root)
		return err == nil && now.complete && maps.Equal(before.files, now.files)
	}, nil
}

type fileEvent struct {
	URI  string `json:"uri"`
	Type int    `json:"type"`
	path string
}

func scan(root string) (sources, error) {
	found := sources{files: map[string]stamp{}, complete: true}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			found.complete = false
			return fs.SkipDir
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") && name != "go.mod" && name != "go.sum" && name != "go.work" {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(found.files) == maxSources {
			found.complete = false
			return fs.SkipAll
		}
		found.files[path] = stamp{size: info.Size(), modified: info.ModTime()}
		return nil
	})
	return found, err
}

func (s sources) changes(now sources) []fileEvent {
	var events []fileEvent
	for path, current := range now.files {
		before, known := s.files[path]
		switch {
		case !known:
			events = append(events, fileEvent{URI(path), fileCreated, path})
		case before != current:
			events = append(events, fileEvent{URI(path), fileChanged, path})
		}
	}
	for path := range s.files {
		if _, kept := now.files[path]; !kept {
			events = append(events, fileEvent{URI(path), fileDeleted, path})
		}
	}
	slices.SortFunc(events, func(a, b fileEvent) int { return strings.Compare(a.URI, b.URI) })
	return events
}

func (s *session) sync(ctx context.Context, changed []fileEvent) error {
	if len(changed) == 0 {
		return nil
	}
	for _, event := range changed {
		if !strings.HasSuffix(event.path, ".go") {
			continue
		}
		if err := s.overlay(ctx, event); err != nil {
			return err
		}
	}
	return s.conn.notify(ctx, watchedFilesParams{Changes: changed})
}

func (s *session) overlay(ctx context.Context, event fileEvent) error {
	document := textDocument{event.URI}
	version := s.open[event.path]
	if event.Type == fileDeleted {
		if version == 0 {
			return nil
		}
		delete(s.open, event.path)
		return s.conn.notify(ctx, didCloseParams{documentParams{document}})
	}
	content, err := os.ReadFile(event.path)
	if err != nil {
		return err
	}
	text := borrow.Own(content)
	s.open[event.path] = version + 1
	if version == 0 {
		return s.conn.notify(ctx, didOpenParams{forDocument[openDocument]{openDocument{document, "go", 1, text}}})
	}
	return s.conn.notify(ctx, didChangeParams{forDocument[versionedDocument]{versionedDocument{document, version + 1}}, []contentChange{{text}}})
}
