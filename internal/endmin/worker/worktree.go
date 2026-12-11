package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathfilter"
)

const (
	discoveryWalkLimit = 50000
	sourceReadLimit    = 1 << 20
)

var (
	errWalkLimitReached = errors.New("source walk limit reached")
	errSourceFound      = errors.New("source found")
)

func discoveryRoot(ctx context.Context, runner Runner, cwd string) string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	if runner == nil {
		return abs
	}
	result, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: 4096}, nil)
	if err != nil || result.Code != 0 {
		return abs
	}
	root := strings.TrimSpace(result.Stdout)
	if root == "" {
		return abs
	}
	return root
}

func skipDir(part string) bool {
	return pathfilter.SkipPart(part)
}

func walkSources(ctx context.Context, root string, fn func(rel string) error) error {
	matcher := ignore.New(root)
	visited := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		visited++
		if visited > discoveryWalkLimit {
			return errWalkLimitReached
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			if skipDir(entry.Name()) || matcher.Ignored(rel, true) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if skipDir(entry.Name()) || matcher.Ignored(rel, false) {
			return nil
		}
		if !SourcePath(rel) {
			return nil
		}
		return fn(rel)
	})
	if errors.Is(err, errWalkLimitReached) {
		return nil
	}
	return err
}

func readSource(root, rel string) ([]byte, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	file, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close(), dir.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Join(errors.New(ErrScoutReadFile), file.Close(), dir.Close())
	}
	data, err := io.ReadAll(io.LimitReader(file, sourceReadLimit+1))
	closeErr := file.Close()
	dirErr := dir.Close()
	if err != nil {
		return nil, errors.Join(err, closeErr, dirErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if dirErr != nil {
		return nil, dirErr
	}
	if len(data) > sourceReadLimit {
		return nil, errors.New(ErrScoutReadFile)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New(ErrScoutReadFile)
	}
	return data, nil
}
