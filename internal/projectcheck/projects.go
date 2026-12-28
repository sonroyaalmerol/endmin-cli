package projectcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func Directory(root, dir string) (string, error) {
	if dir == "" || dir == "." {
		return root, nil
	}
	if !filepath.IsLocal(dir) {
		return "", fmt.Errorf("expected a workspace-relative project directory, got %q", dir)
	}
	path := root
	for _, part := range strings.Split(filepath.Clean(dir), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%q is not a project directory", dir)
		}
	}
	return path, nil
}

func Projects(root string) ([]Command, error) {
	var out []Command
	var visit func(string, int) error
	visit = func(dir string, depth int) error {
		path := filepath.Join(root, dir)
		if dir != "" && exists(filepath.Join(path, ".git")) {
			return nil
		}
		for _, cmd := range Detect(path) {
			cmd.Dir = filepath.ToSlash(dir)
			out = append(out, cmd)
			if len(out) > 128 {
				return fmt.Errorf("too many checks under %s, select a project directory", root)
			}
		}
		if depth == 4 {
			return nil
		}
		entries, err := os.ReadDir(path)
		if dir != "" && (errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			switch name {
			case "node_modules", "vendor", "target", "dist", "build", "testdata", "fixtures", "__pycache__", "venv", "tests", "test", "coverage":
				continue
			}
			if err := visit(filepath.Join(dir, name), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit("", 0)
	return out, err
}

func hasTests(root string, patterns ...string) bool {
	for _, dir := range []string{"", "test", "tests"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			for _, pattern := range patterns {
				if match, err := filepath.Match(pattern, entry.Name()); err == nil && match {
					return true
				}
			}
		}
	}
	return false
}
