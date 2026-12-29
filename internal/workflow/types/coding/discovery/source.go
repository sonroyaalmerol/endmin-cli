package discovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/ignore"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	discoveryWalkLimit = 50000
	sourceReadLimit    = 1 << 20
)

var (
	errWalkLimitReached = errors.New("source walk limit reached")
)

func Root(ctx context.Context, runner adapter.Runner, cwd string) string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	if runner == nil {
		return abs
	}
	root, err := git.Open(cwd).Toplevel(ctx)
	if err != nil || root == "" {
		return abs
	}
	return filepath.Clean(filepath.FromSlash(root))
}

func walkSources(ctx context.Context, root string, fn func(rel string) error) error {
	return walkSourceScope(ctx, root, "", fn)
}

func walkSourceScope(ctx context.Context, root, scope string, fn func(rel string) error) error {
	return walkFiles(ctx, root, scope, func(rel string, source bool) error {
		if !source {
			return nil
		}
		return fn(rel)
	})
}

// walkFiles visits every file that is neither private nor ignored, and says
// whether it is source, which is all the read-only roles may read.
func walkFiles(ctx context.Context, root, scope string, fn func(rel string, source bool) error) error {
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
		// Visit ancestors so ignores and symlink checks apply at each level,
		// but never descend into siblings of a requested file or directory.
		if scope != "" && rel != scope && !strings.HasPrefix(rel, scope+"/") {
			if !entry.IsDir() {
				return nil
			}
			if !strings.HasPrefix(scope, rel+"/") {
				return fs.SkipDir
			}
		}
		if entry.IsDir() {
			if fspath.SkipPathPart(entry.Name()) || matcher.Ignored(rel, true) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if fspath.SkipPathPart(entry.Name()) || matcher.Ignored(rel, false) {
			return nil
		}
		return fn(rel, SourcePath(rel))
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
	if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > sourceReadLimit {
		return nil, errors.Join(ErrScoutReadFile, file.Close(), dir.Close())
	}
	// Reserve one extra byte to detect a file that grew after Stat.
	data := make([]byte, info.Size()+1)
	n, err := io.ReadFull(file, data)
	if err == nil {
		err = ErrScoutReadFile
	} else if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	data = data[:n]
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
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrScoutReadFile
	}
	return data, nil
}
