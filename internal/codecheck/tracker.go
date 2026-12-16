package codecheck

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Git runs git in the project and returns what it printed.
type Git func(ctx context.Context, args ...string) (string, error)

// Tracker knows the files as they were before a worker changed them, so that
// the user's own uncommitted work is never held against the worker.
type Tracker struct {
	root string
	git  Git

	head   string            // the commit at the start
	before map[string]string // files that differed from it already
}

// Track records how the project at root is now. Without Git, or a commit, it
// returns nil, which finds nothing.
func Track(ctx context.Context, root string, git Git) *Tracker {
	t := &Tracker{root: root, git: git, before: map[string]string{}}
	head, err := git(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil
	}
	dirty, err := t.changed(ctx, strings.TrimSpace(head))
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
	t.head = strings.TrimSpace(head)
	return t
}

// changed are the code files that differ from a commit or are not in Git.
func (t *Tracker) changed(ctx context.Context, commit string) ([]string, error) {
	differ, err := t.git(ctx, "diff", "--name-only", "--no-ext-diff", "--relative", "-z", commit)
	if err != nil {
		return nil, err
	}
	added, err := t.git(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	paths := strings.FieldsFunc(differ+"\x00"+added, func(r rune) bool { return r == 0 })
	return slices.DeleteFunc(paths, func(path string) bool { return !checked(path, "") }), nil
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

func (t *Tracker) check(ctx context.Context, name string) []Finding {
	after, err := t.read(name)
	if err != nil || after == "" {
		return nil
	}
	before, known := t.before[name]
	if !known {
		// A file that the commit does not have is new, and an error here.
		if before, err = t.git(ctx, "show", t.head+":./"+name); err != nil {
			before = ""
		}
	}
	return Check(name, before, after)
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
	var found []Finding
	for _, name := range slices.Compact(paths) {
		found = append(found, t.check(ctx, name)...)
	}
	return found
}
