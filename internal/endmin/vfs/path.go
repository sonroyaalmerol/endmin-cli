package vfs

import (
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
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
		if rel, ok := relativeTo(root, cleaned); ok {
			return rel, true
		}
	}
	if runtime.GOOS != "windows" {
		return "", false
	}
	resolved := pathguard.ResolveLenient(cleaned)
	for _, root := range f.roots {
		resolvedRoot := filepath.Clean(pathguard.ResolveLenient(root))
		if !pathguard.Within(resolvedRoot, resolved) {
			continue
		}
		if rel, ok := relFromPrefix(resolvedRoot, resolved); ok {
			return rel, true
		}
	}
	return "", false
}

func relFromPrefix(root, path string) (string, bool) {
	rootParts := strings.Split(strings.TrimRight(filepath.Clean(root), `/\`), string(filepath.Separator))
	pathParts := strings.Split(strings.TrimRight(filepath.Clean(path), `/\`), string(filepath.Separator))
	if len(pathParts) < len(rootParts) {
		return "", false
	}
	for i := range rootParts {
		if !strings.EqualFold(pathParts[i], rootParts[i]) {
			return "", false
		}
	}
	return strings.Join(pathParts[len(rootParts):], "/"), true
}

func relativeTo(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	switch {
	case rel == ".":
		return "", true
	case rel == "..", strings.HasPrefix(rel, "../"):
		return "", false
	}
	return rel, true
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
