package llm

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

const maxWalkEntries = 100_000

type walkStats struct {
	entries   int
	ignored   int
	escaped   int
	truncated bool
}

func walkFiles(ctx context.Context, w workspace, root string, includeIgnored bool, visit func(abs, rel string, info fs.FileInfo) error) (walkStats, error) {
	var stats walkStats
	var matcher *ignore.Matcher
	if !includeIgnored {
		matcher = ignore.New(w.root)
	}
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		stats.entries++
		if stats.entries > maxWalkEntries {
			stats.truncated = true
			return fs.SkipAll
		}
		rel := w.relative(current)
		if entry.IsDir() {
			if current == root {
				return nil
			}
			if entry.Name() == searchSkipDir {
				stats.ignored++
				return fs.SkipDir
			}
			if matcher != nil && matcher.Ignored(rel, true) {
				stats.ignored++
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			resolved, err := pathguard.ResolveExisting(current)
			if err != nil {
				return nil
			}
			if !pathguard.Within(w.root, resolved) {
				stats.escaped++
				return nil
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return nil
			}
			if info.IsDir() {
				stats.ignored++
				return nil
			}
			if matcher != nil && matcher.Ignored(rel, false) {
				stats.ignored++
				return nil
			}
			return visit(current, rel, info)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if matcher != nil && matcher.Ignored(rel, false) {
			stats.ignored++
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		return visit(current, rel, info)
	})
	return stats, err
}

func walkMountFiles(ctx context.Context, fsys fs.FS, root string, visit func(name string, info fs.FileInfo) error) (walkStats, error) {
	var stats walkStats
	err := fs.WalkDir(fsys, root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		stats.entries++
		if stats.entries > maxWalkEntries {
			stats.truncated = true
			return fs.SkipAll
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return visit(name, info)
	})
	return stats, err
}
