package gitx

import (
	"context"
	"io/fs"
	"path/filepath"
)

// ListFiles lists at most limit files under dir, relative to it: those git
// tracks when dir is in a repository, otherwise every file but those in
// .git and node_modules.
func ListFiles(ctx context.Context, dir string, limit int) ([]string, error) {
	files, err := Open(dir).Files(ctx)
	if err == nil && len(files) > 0 {
		return files[:min(len(files), limit)], nil
	}
	return walkFiles(ctx, dir, limit)
}

func walkFiles(ctx context.Context, dir string, limit int) ([]string, error) {
	files := make([]string, 0, 512)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			name := d.Name()
			if path != dir && (name == ".git" || name == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= limit {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// BranchName is the branch checked out in dir; empty when there is none or
// HEAD is detached.
func BranchName(ctx context.Context, dir string) string {
	branch, err := Open(dir).Branch(ctx)
	if err != nil || branch == "HEAD" {
		return ""
	}
	return branch
}
