package codecheck

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

// Tracker knows the files as they were before a worker changed them, so that
// the user's own uncommitted work is never held against the worker.
type Tracker struct {
	root string
	git  *git.Git

	head   string            // the commit at the start
	before map[string]string // files that differed from it already
	heard  atomic.Pointer[Heard]
}

// Hear takes what the user said in this run, for the project not to repeat.
func (t *Tracker) Hear(texts ...string) {
	if t != nil {
		heard := Hear(texts...)
		t.heard.Store(&heard)
	}
}

// Track records how the project at root is now. Without Git, or a commit, it
// returns nil, which finds nothing.
func Track(ctx context.Context, root string) *Tracker {
	t := &Tracker{root: root, git: git.Open(root), before: map[string]string{}}
	head, err := t.git.Head(ctx)
	if err != nil {
		return nil
	}
	dirty, err := t.changed(ctx, head)
	if err != nil {
		return nil
	}
	for _, path := range dirty {
		content, err := t.read(path)
		if err != nil {
			return nil
		}
		t.before[path] = content
	}
	t.head = head
	return t
}

// changed are the files that differ from a commit or are not in Git.
func (t *Tracker) changed(ctx context.Context, commit string) ([]string, error) {
	differ, err := t.git.DiffStat(ctx, git.DiffOptions{From: commit, Relative: true})
	if err != nil {
		return nil, err
	}
	paths, err := t.git.Untracked(ctx)
	if err != nil {
		return nil, err
	}
	for _, st := range differ {
		paths = append(paths, st.Path)
	}
	return slices.DeleteFunc(paths, skipped), nil
}

// read returns a file of the project; one that is gone, or too large to be
// written by hand, is empty.
func (t *Tracker) read(path string) (string, error) {
	full := filepath.Join(t.root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) || err == nil && (!info.Mode().IsRegular() || info.Size() > maxSize) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(full)
	return string(content), err
}

// check finds what the change of one file breaks, and whether the change
// made the file.
func (t *Tracker) check(ctx context.Context, name string, heard Heard) (found []Finding, made bool) {
	after, err := t.read(name)
	if err != nil || after == "" {
		return nil, false
	}
	before, known := t.before[name]
	if !known {
		original, err := t.git.FileAt(ctx, t.head, name)
		made = err != nil
		before = string(original)
	}
	return append(Check(name, before, after), instructions(name, before, after, heard)...), made
}

// Findings returns what the whole change breaks now.
func (t *Tracker) Findings(ctx context.Context) []Finding {
	if t == nil {
		return nil
	}
	paths, err := t.changed(ctx, t.head)
	if err != nil {
		return nil
	}
	paths = slices.AppendSeq(paths, maps.Keys(t.before))
	slices.Sort(paths)
	var heard Heard
	if said := t.heard.Load(); said != nil {
		heard = *said
	}
	var found []Finding
	var made []string
	for _, name := range slices.Compact(paths) {
		more, isNew := t.check(ctx, name, heard)
		found = append(found, more...)
		if isNew {
			made = append(made, name)
		}
	}
	return append(found, layout(t.root, made)...)
}
