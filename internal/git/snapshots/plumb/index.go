package plumb

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/format/index"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

func (p *plumb) readIndex() (*index.Index, error) {
	idx := &index.Index{Version: 2}
	data, err := os.ReadFile(p.index)
	if errors.Is(err, fs.ErrNotExist) {
		return idx, nil
	}
	if err != nil {
		return nil, err
	}
	if err := index.NewDecoder(bytes.NewReader(data)).Decode(idx); err != nil {
		return nil, err
	}
	return idx, nil
}

// writeIndex replaces the index as git does: through a lock file.
func (p *plumb) writeIndex(idx *index.Index) error {
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Name < idx.Entries[j].Name })
	idx.Cache, idx.ResolveUndo, idx.EndOfIndexEntry = nil, nil, nil
	if idx.Version == 0 || idx.Version > 3 {
		idx.Version = 2
	}
	var b bytes.Buffer
	if err := index.NewEncoder(&b).Encode(idx); err != nil {
		return err
	}
	lock := p.index + ".lock"
	if err := os.WriteFile(lock, b.Bytes(), 0o644); err != nil {
		return err
	}
	return fileio.Replace(lock, p.index)
}

func (p *plumb) path(name string) string {
	return filepath.Join(p.workTree, filepath.FromSlash(name))
}

// disk is a file of the working tree as a blob, stored when store is set.
func (p *plumb) disk(name string, store bool) (git.Blob, os.FileInfo, error) {
	full := p.path(name)
	info, err := os.Lstat(full)
	if err != nil {
		return git.Blob{}, nil, err
	}
	var data []byte
	mode := filemode.Regular
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(full)
		if err != nil {
			return git.Blob{}, nil, err
		}
		data, mode = []byte(filepath.ToSlash(target)), filemode.Symlink
	case info.Mode().IsRegular():
		if data, err = os.ReadFile(full); err != nil {
			return git.Blob{}, nil, err
		}
		if info.Mode()&0o111 != 0 {
			mode = filemode.Executable
		}
	default:
		return git.Blob{}, info, errors.New("not a file")
	}
	hash := plumbing.ComputeHash(plumbing.BlobObject, data)
	if store {
		if hash, err = git.WriteBlob(p.objects, data); err != nil {
			return git.Blob{}, nil, err
		}
	}
	return git.Blob{Hash: hash, Mode: mode}, info, nil
}

// stamp sets what an index entry knows of a file's state on disk.
func stamp(e *index.Entry, info os.FileInfo) {
	e.ModifiedAt, e.CreatedAt = info.ModTime(), info.ModTime()
	e.Size = uint32(info.Size())
}

// changed says whether the file of an entry differs from it on disk; a file
// whose size and time are as the entry has them is taken to be the same, as
// git takes it.
func (p *plumb) changed(e *index.Entry) bool {
	info, err := os.Lstat(p.path(e.Name))
	if err != nil {
		return true
	}
	if info.Mode()&os.ModeSymlink == 0 && !info.Mode().IsRegular() {
		return true
	}
	if !e.ModifiedAt.IsZero() && uint32(info.Size()) == e.Size && info.ModTime().Equal(e.ModifiedAt) {
		exec := info.Mode()&0o111 != 0
		return exec != (e.Mode == filemode.Executable)
	}
	blob, _, err := p.disk(e.Name, false)
	return err != nil || blob.Hash != e.Hash || blob.Mode != e.Mode
}

// ignorer tells ignored paths, with the rules git takes with
// --exclude-standard: the .gitignore of each directory, info/exclude and the
// user's excludes file.
type ignorer struct {
	p        *plumb
	patterns map[string][]gitignore.Pattern // by directory, from the root
}

func (p *plumb) ignorer() *ignorer {
	ig := &ignorer{p: p, patterns: map[string][]gitignore.Pattern{}}
	var top []gitignore.Pattern
	files := []string{filepath.Join(p.gitDir, "info", "exclude")}
	if file := p.configValue("core", "excludesFile"); file != "" {
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(file, "~/") {
			file = filepath.Join(home, file[2:])
		}
		files = append(files, file)
	} else if home, err := os.UserHomeDir(); err == nil {
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".config")
		}
		files = append(files, filepath.Join(xdg, "git", "ignore"))
	}
	for _, file := range files {
		top = append(readPatterns(file, nil), top...)
	}
	ig.patterns[""] = append(top, readPatterns(filepath.Join(p.workTree, ".gitignore"), nil)...)
	return ig
}

func readPatterns(file string, domain []string) []gitignore.Pattern {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out []gitignore.Pattern
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, gitignore.ParsePattern(line, domain))
	}
	return out
}

// enter reads the .gitignore of a directory below the root.
func (ig *ignorer) enter(dir string) []gitignore.Pattern {
	if found, ok := ig.patterns[dir]; ok {
		return found
	}
	parent := ""
	if i := strings.LastIndexByte(dir, '/'); i >= 0 {
		parent = dir[:i]
	}
	inherited := ig.enter(parent)
	own := readPatterns(filepath.Join(ig.p.workTree, filepath.FromSlash(dir), ".gitignore"), strings.Split(dir, "/"))
	all := append(append([]gitignore.Pattern(nil), inherited...), own...)
	ig.patterns[dir] = all
	return all
}

func (ig *ignorer) ignored(name string, isDir bool) bool {
	dir := ""
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		dir = name[:i]
	}
	patterns := ig.enter(dir)
	return len(patterns) > 0 && gitignore.NewMatcher(patterns).Match(strings.Split(name, "/"), isDir)
}

// walk calls found for the paths of the working tree that are not tracked:
// files, and directories that hold a repository of their own or, with
// directories, are ignored whole. With exclude the rules of
// --exclude-standard apply, and ignored ones go to found only with ignored,
// the others only without.
func (p *plumb) walk(tracked map[string]bool, exclude, ignored, directories bool, found func(name string)) error {
	ig := p.ignorer()
	if !exclude {
		ig = nil
	}
	dirs := map[string]bool{}
	for name := range tracked {
		for i := range len(name) {
			if name[i] == '/' {
				dirs[name[:i]] = true
			}
		}
	}
	var visit func(dir string, inIgnored bool) error
	visit = func(dir string, inIgnored bool) error {
		entries, err := os.ReadDir(filepath.Join(p.workTree, filepath.FromSlash(dir)))
		if err != nil {
			return nil // what cannot be read is not listed, as git does
		}
		for _, entry := range entries {
			if err := p.ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if dir != "" {
				name = dir + "/" + name
			}
			if entry.Name() == ".git" {
				continue
			}
			isDir := entry.IsDir()
			if tracked[name] {
				continue
			}
			skip := inIgnored || ig != nil && ig.ignored(name, isDir)
			if !isDir {
				if skip == ignored {
					found(name)
				}
				continue
			}
			if dirs[name] {
				if err := visit(name, skip); err != nil {
					return err
				}
				continue
			}
			if _, err := os.Lstat(filepath.Join(p.path(name), ".git")); err == nil {
				if skip == ignored {
					found(name + "/")
				}
				continue
			}
			if skip && ignored && directories {
				found(name + "/")
				continue
			}
			if skip && !ignored {
				continue
			}
			if err := visit(name, skip); err != nil {
				return err
			}
		}
		return nil
	}
	return visit("", false)
}
