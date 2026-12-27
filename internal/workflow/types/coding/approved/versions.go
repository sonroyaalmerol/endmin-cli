// Package approved keeps what an approved pass review saw of each file, so the
// next review is shown only what changed after it.
package approved

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

const (
	noteDir         = "approved"
	present         = '+'
	absent          = '-'
	maxVersionBytes = 1 << 20
)

type Versions map[string][]byte

func Read(root string, files []string) (Versions, error) {
	versions := make(Versions, len(files))
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file))
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			versions[file] = []byte{absent}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > maxVersionBytes {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		versions[file] = append([]byte{present}, data...)
	}
	return versions, nil
}

func (v Versions) Keep(store workflow.Store, run string) error {
	for file, version := range v {
		if _, err := store.WriteNote(run, noteName(file), string(version)); err != nil {
			return err
		}
	}
	return nil
}

func (v Versions) Diff(store workflow.Store, run string, files []string) (diff string, unseen []string, err error) {
	before, after := map[string]git.Blob{}, map[string]git.Blob{}
	blobs := map[plumbing.Hash][]byte{}
	add := func(side map[string]git.Blob, file string, version []byte) {
		if len(version) == 0 || version[0] != present {
			return
		}
		hash := plumbing.ComputeHash(plumbing.BlobObject, version[1:])
		blobs[hash] = version[1:]
		side[file] = git.Blob{Hash: hash, Mode: filemode.Regular}
	}
	for _, file := range files {
		now, read := v[file]
		if !read {
			unseen = append(unseen, file)
			continue
		}
		seen, err := store.ReadFile(filepath.Join(store.RunDir(run), noteName(file)))
		if errors.Is(err, fs.ErrNotExist) {
			unseen = append(unseen, file)
			continue
		}
		if err != nil {
			return "", nil, err
		}
		add(before, file, seen)
		add(after, file, now)
	}
	diff, _, err = git.Patch(before, after, func(blob git.Blob) ([]byte, error) { return blobs[blob.Hash], nil }, "a/", "b/")
	return diff, unseen, err
}

func noteName(file string) string {
	return filepath.Join(noteDir, progress.Key(file))
}
