// Package fstools holds the tools that edit, find and read the files of a workspace.
package fstools

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
)

type Workspace interface {
	Root() string
	Resolve(ctx context.Context, arg string) (string, error)
	ResolveRead(ctx context.Context, arg string) (string, error)
	Nearest(path string, err error) error
	Relative(path string) string
	RelativeTo(base, path string) string
	RootFor(path string) string
	Within(path string) bool
	Hidden(path string) bool
	MountKey(arg string) (string, fs.FS, bool)
	MountPrefix() string
}

const searchSkipDir = ".git"

const maxWalkEntries = 100_000

type walkStats struct {
	entries   int
	ignored   int
	escaped   int
	truncated bool
}

func walkFiles(ctx context.Context, w Workspace, root string, includeIgnored bool, visit func(abs, rel string, info fs.FileInfo) error) (walkStats, error) {
	var stats walkStats
	base := w.RootFor(root)
	var matcher *ignore.Matcher
	if !includeIgnored {
		matcher = ignore.New(base)
	}
	outsideRoot := !w.Within(root)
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
		if current != root && (w.Hidden(current) || outsideRoot && !fspath.ReadableBelow(root, current)) {
			stats.escaped++
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel := w.Relative(current)
		matcherRel := rel
		if matcher != nil && base != w.Root() {
			matcherRel = w.RelativeTo(base, current)
		}
		if entry.IsDir() {
			if current == root {
				return nil
			}
			if entry.Name() == searchSkipDir {
				stats.ignored++
				return fs.SkipDir
			}
			if matcher != nil && matcher.Ignored(matcherRel, true) {
				stats.ignored++
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			resolved, err := fspath.ResolveExisting(current)
			if err != nil {
				return nil
			}
			if !w.Within(resolved) {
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
			if matcher != nil && matcher.Ignored(matcherRel, false) {
				stats.ignored++
				return nil
			}
			return visit(current, rel, info)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if matcher != nil && matcher.Ignored(matcherRel, false) {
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
