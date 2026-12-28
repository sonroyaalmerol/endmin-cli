// Package approved keeps what an approved pass review or a recorded check saw of
// each file, so a later look is shown only what changed after it.
package approved

import (
	"bytes"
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
	Reviewed Mark = "approved"
	Checked  Mark = "checked"

	present         = 'r'
	executable      = 'x'
	unavailable     = '?'
	absent          = '-'
	maxVersionBytes = 1 << 20
)

// Mark is the event whose view of the files is kept.
type Mark string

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
			versions[file] = []byte{unavailable}
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		kind := byte(present)
		if info.Mode().Perm()&0111 != 0 {
			kind = executable
		}
		versions[file] = append([]byte{kind}, data...)
	}
	return versions, nil
}

func (v Versions) Keep(store workflow.Store, run string, mark Mark) error {
	for file, version := range v {
		if _, err := store.WriteNote(run, mark.note(file), string(version)); err != nil {
			return err
		}
	}
	return nil
}

func (v Versions) Diff(store workflow.Store, run string, mark Mark, files []string) (diff string, unseen []string, err error) {
	before, after := map[string]git.Blob{}, map[string]git.Blob{}
	blobs := map[plumbing.Hash][]byte{}
	add := func(side map[string]git.Blob, file string, version []byte) {
		if version[0] == absent {
			return
		}
		hash := plumbing.ComputeHash(plumbing.BlobObject, version[1:])
		blobs[hash] = version[1:]
		mode := filemode.Regular
		if version[0] == executable {
			mode = filemode.Executable
		}
		side[file] = git.Blob{Hash: hash, Mode: mode}
	}
	for _, file := range files {
		now, read := v[file]
		if !read || !known(now) {
			unseen = append(unseen, file)
			continue
		}
		seen, err := store.ReadFile(filepath.Join(store.RunDir(run), mark.note(file)))
		if errors.Is(err, fs.ErrNotExist) {
			unseen = append(unseen, file)
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !known(seen) {
			unseen = append(unseen, file)
			continue
		}
		add(before, file, seen)
		add(after, file, now)
	}
	diff, _, err = git.Patch(before, after, func(blob git.Blob) ([]byte, error) { return blobs[blob.Hash], nil }, "a/", "b/")
	return diff, unseen, err
}

func known(version []byte) bool {
	return len(version) > 0 && (version[0] == present || version[0] == executable || version[0] == absent)
}

func (m Mark) note(file string) string {
	return filepath.Join(string(m), progress.Key(file))
}

func (v Versions) Current(store workflow.Store, run string) (map[string]bool, error) {
	current := make(map[string]bool)
	for file, version := range v {
		if !known(version) {
			continue
		}
		seen, err := store.ReadFile(filepath.Join(store.RunDir(run), Reviewed.note(file)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if bytes.Equal(version, seen) {
			current[file] = true
		}
	}
	return current, nil
}
