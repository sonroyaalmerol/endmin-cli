package vfs

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

var ErrOutside = errors.New("vfs: path outside the virtual root")

func canonicalRoot(prefix string) (string, error) {
	abs, err := filepath.Abs(prefix)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	current := abs
	var rest []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if len(rest) == 0 {
				return resolved, nil
			}
			slices.Reverse(rest)
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		rest = append(rest, filepath.Base(current))
		current = parent
	}
}

func (f *FS) Contains(abs string) bool {
	_, ok := f.Rel(abs)
	return ok
}

func (f *FS) Rel(abs string) (string, bool) {
	if !filepath.IsAbs(abs) {
		return "", false
	}
	cleaned := filepath.Clean(abs)
	for _, root := range f.roots {
		rel, err := filepath.Rel(root, cleaned)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		switch {
		case rel == ".":
			return "", true
		case rel == "..", strings.HasPrefix(rel, "../"):
			continue
		}
		return rel, true
	}
	return "", false
}

func (f *FS) key(name string) (string, error) {
	if filepath.IsAbs(name) {
		rel, ok := f.Rel(name)
		if !ok {
			return "", ErrOutside
		}
		return rel, nil
	}
	if !fs.ValidPath(name) {
		return "", fs.ErrInvalid
	}
	if name == "." {
		return "", nil
	}
	return name, nil
}

func joinKey(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
