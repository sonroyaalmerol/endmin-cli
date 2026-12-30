// Package vfs serves the workflow store's files to a stage as a file system
// that shows only what the stage may read.
package vfs

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

type StageFiles struct {
	Store  workflow.Store
	Marker spec.Marker
}

// ReadableUnder says whether the stage may read the store file key, or for a
// directory any file under it.
func ReadableUnder(store workflow.Store, marker spec.Marker, key string) bool {
	found := false
	err := fs.WalkDir(store.FS, key, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if store.VirtualReadProblem(store.Workspace(), marker, filepath.Join(store.Workspace(), filepath.FromSlash(name))) == "" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return err == nil && found
}

func NativeProblem(store workflow.Store, cwd string, marker spec.Marker, tool, path string) string {
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(path, "@"))
	if path == "" || !Contains(store, target) {
		return ""
	}
	if tool == "edit" || tool == "write" {
		return workflow.ErrNativeVirtual
	}
	return store.StageReadProblem(cwd, marker, target)
}

func (f StageFiles) Rel(abs string) (string, bool) {
	return f.Store.FS.Rel(abs)
}

func (f StageFiles) visible(op, name string) error {
	if fs.ValidPath(name) && ReadableUnder(f.Store, f.Marker, name) {
		return nil
	}
	return &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
}

func (f StageFiles) Open(name string) (fs.File, error) {
	if err := f.visible("open", name); err != nil {
		return nil, err
	}
	return f.Store.FS.Open(name)
}

func (f StageFiles) Stat(name string) (fs.FileInfo, error) {
	if err := f.visible("stat", name); err != nil {
		return nil, err
	}
	return f.Store.FS.Stat(name)
}

func (f StageFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.visible("readdir", name); err != nil {
		return nil, err
	}
	entries, err := f.Store.FS.ReadDir(name)
	return slices.DeleteFunc(entries, func(entry fs.DirEntry) bool {
		return !ReadableUnder(f.Store, f.Marker, filepath.ToSlash(filepath.Join(name, entry.Name())))
	}), err
}

type StoreFiles struct {
	Store workflow.Store
}

func (f StoreFiles) ReadFile(path string) ([]byte, error) {
	return f.Store.ReadFile(path)
}

func (f StoreFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return f.Store.WriteFile(path, data, perm)
}

func (f StoreFiles) Stat(path string) (fs.FileInfo, error) {
	return f.Store.Stat(path)
}

func Contains(store workflow.Store, path string) bool {
	if store.FS == nil {
		return false
	}
	return store.FS.Contains(path)
}

func Read(store workflow.Store, cwd string, marker spec.Marker, path string) ([]byte, error) {
	if problem := store.VirtualReadProblem(cwd, marker, path); problem != "" {
		return nil, errors.New(problem)
	}
	target := workflow.ResolveInput(cwd, strings.TrimPrefix(strings.TrimSpace(path), "@"))
	return store.ReadFile(target)
}
