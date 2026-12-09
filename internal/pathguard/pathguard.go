package pathguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func ResolveExisting(path string) (string, error) {
	return resolve(path, false)
}

func ResolveLenient(path string) string {
	resolved, err := resolve(path, true)
	if err != nil {
		return path
	}
	return resolved
}

func resolve(path string, lenient bool) (string, error) {
	suffix := ""
	current := path
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if suffix == "" {
				return resolved, nil
			}
			return filepath.Join(resolved, suffix), nil
		}
		if !lenient && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return path, nil
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
		current = parent
	}
}

func Within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if filepath.IsAbs(relative) {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func Cwd(explicit string) (string, error) {
	dir := explicit
	if dir == "" {
		current, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = current
	}
	return filepath.Abs(dir)
}

func NormalizeDirs(groups ...[]string) []string {
	total := 0
	for _, group := range groups {
		total += len(group)
	}
	seen := make(map[string]bool, total)
	out := make([]string, 0, total)
	for _, group := range groups {
		for _, dir := range group {
			trimmed := strings.TrimSpace(dir)
			if trimmed == "" {
				continue
			}
			abs, err := filepath.Abs(trimmed)
			if err != nil {
				continue
			}
			if seen[abs] {
				continue
			}
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}
