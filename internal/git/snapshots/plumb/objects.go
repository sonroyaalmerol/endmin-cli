package plumb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

func (p *plumb) diffTree(args []string) ([]byte, error) {
	flags, rest := split(args)
	has := func(flag string) bool { _, ok := flags[flag]; return ok }
	if len(rest) != 2 {
		return nil, fmt.Errorf("%w: diff-tree %v", errPlumbUnknown, args)
	}
	from, err := p.files(rest[0])
	if err != nil {
		return nil, err
	}
	to, err := p.files(rest[1])
	if err != nil {
		return nil, err
	}
	var names []string
	for name, blob := range from {
		if to[name] != blob {
			names = append(names, name)
		}
	}
	for name := range to {
		if _, ok := from[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if has("-p") {
		changedFrom, changedTo := map[string]git.Blob{}, map[string]git.Blob{}
		for _, name := range names {
			if blob, ok := from[name]; ok {
				changedFrom[name] = blob
			}
			if blob, ok := to[name]; ok {
				changedTo[name] = blob
			}
		}
		text, _, err := git.Patch(changedFrom, changedTo, func(b git.Blob) ([]byte, error) { return p.objects.blob(b.Hash) }, flagOr(flags, "--src-prefix", "a/"), flagOr(flags, "--dst-prefix", "b/"))
		return []byte(text), err
	}
	var out []byte
	for _, name := range names {
		a, inFrom := from[name]
		b, inTo := to[name]
		switch {
		case has("--name-only"):
			out = append(append(out, name...), 0)
		case has("--raw"):
			status := byte('M')
			if !inFrom {
				status = 'A'
			} else if !inTo {
				status = 'D'
			}
			out = fmt.Appendf(out, ":%06o %06o %s %s %c\x00%s\x00", uint32(a.Mode), uint32(b.Mode), a.Hash, b.Hash, status, name)
		case has("--numstat"):
			added, deleted, binary, err := p.count(a, inFrom, b, inTo)
			if err != nil {
				return nil, err
			}
			if binary {
				out = fmt.Appendf(out, "-\t-\t%s\x00", name)
			} else {
				out = fmt.Appendf(out, "%d\t%d\t%s\x00", added, deleted, name)
			}
		default:
			return nil, fmt.Errorf("%w: diff-tree %v", errPlumbUnknown, args)
		}
	}
	return out, nil
}

func flagOr(flags map[string]string, name, fallback string) string {
	if v, ok := flags[name]; ok {
		return v
	}
	return fallback
}

// count is how many lines turning a into b adds and takes away.
func (p *plumb) count(a git.Blob, inA bool, b git.Blob, inB bool) (added, deleted int, binary bool, err error) {
	from, to := map[string]git.Blob{}, map[string]git.Blob{}
	if inA {
		from["f"] = a
	}
	if inB {
		to["f"] = b
	}
	_, stats, err := git.Patch(from, to, func(blob git.Blob) ([]byte, error) { return p.objects.blob(blob.Hash) }, "a/", "b/")
	if err != nil || len(stats) == 0 {
		return 0, 0, false, err
	}
	return stats[0].Added, stats[0].Deleted, stats[0].Binary, nil
}

func (p *plumb) lsTree(args []string) ([]byte, error) {
	_, rest := split(args)
	if len(rest) != 1 {
		return nil, fmt.Errorf("%w: ls-tree %v", errPlumbUnknown, args)
	}
	files, err := p.files(rest[0])
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []byte
	for _, name := range names {
		blob := files[name]
		kind := "blob"
		if blob.Mode == filemode.Submodule {
			kind = "commit"
		}
		out = fmt.Appendf(out, "%06o %s %s\t%s\x00", uint32(blob.Mode), kind, blob.Hash, name)
	}
	return out, nil
}

func (p *plumb) catFile(args []string) ([]byte, error) {
	var out []byte
	batch := slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--batch=") })
	for _, line := range p.lines() {
		id := strings.TrimSpace(line)
		if id == "" {
			continue
		}
		hash := plumbing.NewHash(id)
		gitObject, err := p.objects.EncodedObject(plumbing.AnyObject, hash)
		if err != nil {
			out = fmt.Appendf(out, "%s missing\n", id)
			continue
		}
		out = fmt.Appendf(out, "%s %d\n", hash, gitObject.Size())
		if batch {
			data, err := p.objects.blob(hash)
			if err != nil {
				return nil, err
			}
			out = append(append(out, data...), '\n')
		}
	}
	return out, nil
}

func (p *plumb) mktree() ([]byte, error) {
	if len(p.stdin) > 0 {
		return nil, fmt.Errorf("%w: mktree with entries", errPlumbUnknown)
	}
	hash, err := git.WriteTree(p.objects, nil)
	if err != nil {
		return nil, err
	}
	return []byte(hash.String() + "\n"), nil
}

// fetch copies what a ref of another repository holds here, under another
// name: fetch [options] <repository> +<ref>:<ref>.
func (p *plumb) fetch(args []string) error {
	_, rest := split(args)
	if len(rest) != 2 {
		return fmt.Errorf("%w: fetch %v", errPlumbUnknown, args)
	}
	source := openObjects(filepath.Join(p.abs(rest[0]), "objects"), nil)
	sourceRefs := storageOf(filepath.Join(p.abs(rest[0]), "objects"))
	src, dst, ok := strings.Cut(strings.TrimPrefix(rest[1], "+"), ":")
	if !ok {
		return fmt.Errorf("%w: fetch %v", errPlumbUnknown, args)
	}
	ref, err := sourceRefs.Reference(plumbing.ReferenceName(src))
	if err != nil {
		return err
	}
	if err := copyObjects(source, p.objects, ref.Hash()); err != nil {
		return err
	}
	return p.refs.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(dst), ref.Hash()))
}

// copyObjects copies a commit, its history, trees and blobs, as far as the
// target lacks them.
func copyObjects(from, to *objects, commit plumbing.Hash) error {
	queue := []plumbing.Hash{commit}
	seen := map[plumbing.Hash]bool{}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if seen[at] {
			continue
		}
		seen[at] = true
		sourceObject, err := from.EncodedObject(plumbing.AnyObject, at)
		if err != nil {
			return err
		}
		switch sourceObject.Type() {
		case plumbing.CommitObject:
			c, err := object.DecodeCommit(from, sourceObject)
			if err != nil {
				return err
			}
			queue = append(append(queue, c.TreeHash), c.ParentHashes...)
		case plumbing.TreeObject:
			t, err := object.DecodeTree(from, sourceObject)
			if err != nil {
				return err
			}
			for _, e := range t.Entries {
				if e.Mode != filemode.Submodule {
					queue = append(queue, e.Hash)
				}
			}
		}
		if to.HasEncodedObject(at) == nil {
			continue
		}
		if _, err := to.write.SetEncodedObject(sourceObject); err != nil {
			return err
		}
	}
	return nil
}

// reset makes the index HEAD's files, keeping what it knows of those on disk
// that are the same.
func (p *plumb) reset() error {
	files, err := p.files("HEAD")
	if err != nil {
		return err
	}
	idx := &index.Index{Version: 2}
	for name, blob := range files {
		entry := &index.Entry{Name: name, Hash: blob.Hash, Mode: blob.Mode}
		if disk, info, err := p.disk(name, false); err == nil && disk == blob {
			stamp(entry, info)
		}
		idx.Entries = append(idx.Entries, entry)
	}
	return p.writeIndex(idx)
}

// worktree checks a commit out into a directory of its own, as plain files.
func (p *plumb) worktree(args []string) error {
	_, rest := split(args)
	if len(rest) == 0 {
		return fmt.Errorf("%w: worktree %v", errPlumbUnknown, args)
	}
	switch rest[0] {
	case "prune":
		entries, err := os.ReadDir(filepath.Join(p.gitDir, "worktrees"))
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			dir := filepath.Join(p.gitDir, "worktrees", entry.Name())
			if data, err := os.ReadFile(filepath.Join(dir, "checkout")); err == nil {
				if _, err := os.Stat(strings.TrimSpace(string(data))); err == nil {
					continue
				}
			}
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
		}
		return nil
	case "remove":
		if len(rest) != 2 {
			return fmt.Errorf("%w: worktree %v", errPlumbUnknown, args)
		}
		return errors.Join(os.RemoveAll(rest[1]), os.RemoveAll(filepath.Join(p.gitDir, "worktrees", filepath.Base(rest[1]))))
	case "add":
		if len(rest) != 3 {
			return fmt.Errorf("%w: worktree %v", errPlumbUnknown, args)
		}
		commit, err := p.resolve(rest[2] + "^{commit}")
		if err != nil {
			return err
		}
		files, err := p.files(rest[2])
		if err != nil {
			return err
		}
		for name, blob := range files {
			full := filepath.Join(rest[1], filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return err
			}
			data, err := p.objects.blob(blob.Hash)
			if err != nil {
				return err
			}
			switch blob.Mode {
			case filemode.Symlink:
				err = os.Symlink(filepath.FromSlash(string(data)), full)
			case filemode.Executable:
				err = os.WriteFile(full, data, 0o755)
			case filemode.Submodule:
				err = os.MkdirAll(full, 0o755)
			default:
				err = os.WriteFile(full, data, 0o644)
			}
			if err != nil {
				return err
			}
		}
		return p.checkoutRepo(rest[1], commit, files)
	}
	return fmt.Errorf("%w: worktree %v", errPlumbUnknown, args)
}

// checkoutRepo makes dir, which has the files of commit, a repository at it
// that borrows the objects it needs. Its Git directory is beside this one,
// and dir has a .git file that names it, as git worktree does.
func (p *plumb) checkoutRepo(dir string, commit plumbing.Hash, files map[string]git.Blob) error {
	gitDir := filepath.Join(p.gitDir, "worktrees", filepath.Base(dir))
	if err := os.RemoveAll(gitDir); err != nil {
		return err
	}
	q := &plumb{ctx: p.ctx, cwd: gitDir, env: p.env, config: p.config}
	if err := q.init([]string{"--quiet", "--bare", "."}); err != nil {
		return err
	}
	config := "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n"
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(config), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(gitDir, "checkout"), []byte(dir+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+filepath.ToSlash(gitDir)+"\n"), 0o644); err != nil {
		return err
	}
	q.cwd = dir
	alternates := strings.Join(slices.Clone(p.objects.dirs), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(gitDir, "objects", "info", "alternates"), []byte(alternates), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte(commit.String()+"\n"), 0o644); err != nil {
		return err
	}
	if err := q.open(); err != nil {
		return err
	}
	idx := &index.Index{Version: 2}
	for name, blob := range files {
		entry := &index.Entry{Name: name, Hash: blob.Hash, Mode: blob.Mode}
		if info, err := os.Lstat(q.path(name)); err == nil {
			stamp(entry, info)
		}
		idx.Entries = append(idx.Entries, entry)
	}
	return q.writeIndex(idx)
}

// prune deletes the loose objects that nothing reaches and that are older
// than --expire.
func (p *plumb) prune(args []string) error {
	flags, _ := split(args)
	expire, err := time.Parse("2006-01-02T15:04:05Z", flags["--expire"])
	if err != nil {
		return fmt.Errorf("%w: prune %v", errPlumbUnknown, args)
	}
	reached := map[plumbing.Hash]bool{}
	var reach func(hash plumbing.Hash)
	reach = func(hash plumbing.Hash) {
		if reached[hash] {
			return
		}
		reached[hash] = true
		gitObject, err := p.objects.EncodedObject(plumbing.AnyObject, hash)
		if err != nil {
			return
		}
		switch gitObject.Type() {
		case plumbing.CommitObject:
			if c, err := object.DecodeCommit(p.objects, gitObject); err == nil {
				reach(c.TreeHash)
				for _, parent := range c.ParentHashes {
					reach(parent)
				}
			}
		case plumbing.TreeObject:
			if t, err := object.DecodeTree(p.objects, gitObject); err == nil {
				for _, e := range t.Entries {
					reach(e.Hash)
				}
			}
		}
	}
	iter, err := p.refs.IterReferences()
	if err != nil {
		return err
	}
	if err := iter.ForEach(func(r *plumbing.Reference) error {
		if r.Type() == plumbing.HashReference {
			reach(r.Hash())
		}
		return nil
	}); err != nil {
		return err
	}
	// What an index has stays, as git keeps it.
	matches, err := filepath.Glob(filepath.Join(p.gitDir, "index*"))
	if err != nil {
		return err
	}
	for _, file := range matches {
		q := *p
		q.index = file
		if idx, err := q.readIndex(); err == nil {
			for _, e := range idx.Entries {
				reached[e.Hash] = true
			}
		}
	}
	objectDir := filepath.Join(p.common, "objects")
	return p.objects.write.ForEachObjectHash(func(hash plumbing.Hash) error {
		if reached[hash] {
			return nil
		}
		path := filepath.Join(objectDir, hash.String()[:2], hash.String()[2:])
		if info, err := os.Stat(path); err == nil && info.ModTime().Before(expire) {
			return os.Remove(path)
		}
		return nil
	})
}
