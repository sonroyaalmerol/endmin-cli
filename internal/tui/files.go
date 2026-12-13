package tui

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxFiles = 20000

func defaultFiles(ctx context.Context, cwd string) ([]string, error) {
	files, err := gitFiles(ctx, cwd)
	if err == nil && len(files) > 0 {
		return files, nil
	}
	return walkFiles(ctx, cwd)
}

func gitFiles(ctx context.Context, cwd string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--others", "--exclude-standard")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, 256)
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		files = append(files, line)
		if len(files) >= maxFiles {
			break
		}
	}
	return files, nil
}

func walkFiles(ctx context.Context, cwd string) ([]string, error) {
	files := make([]string, 0, 512)
	err := filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			name := d.Name()
			if path != cwd && (name == ".git" || name == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(cwd, path)
		if err != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func defaultBranch(cwd string) string {
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(out))
	if branch == "HEAD" {
		return ""
	}
	return branch
}

type filesMsg struct {
	files []string
	err   error
}
