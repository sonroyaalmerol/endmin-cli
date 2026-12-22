package git

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const headRef = "HEAD"

// repo opens the repository that holds Dir, and its root.
func (g *Git) repo() (*gogit.Repository, string, error) {
	// git cannot start in a directory that is not there.
	if info, err := os.Stat(g.Dir); err != nil || !info.IsDir() {
		return nil, "", fmt.Errorf("%w: %s is no directory", ErrNoRepository, g.Dir)
	}
	repo, err := gogit.PlainOpenWithOptions(g.Dir, &gogit.PlainOpenOptions{DetectDotGit: true, EnableDotGitCommonDir: true})
	if err != nil {
		if errors.Is(err, gogit.ErrRepositoryNotExists) {
			return nil, "", fmt.Errorf("%w: %s", ErrNoRepository, g.Dir)
		}
		return nil, "", err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrNoRepository, err)
	}
	return repo, wt.Filesystem.Root(), nil
}

// rooted turns paths given from Dir into paths from the root.
func (g *Git) rooted(root string, paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(g.Dir, p)
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			rel = p
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

// within says whether a path from the root is one of paths or under one.
func within(name string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		if p == "." || p == "" || name == p || strings.HasPrefix(name, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

// fromDir turns a path from the root into one from Dir, as git ls-files
// writes it.
func (g *Git) fromDir(root, name string) string {
	rel, err := filepath.Rel(g.Dir, filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		return name
	}
	return filepath.ToSlash(rel)
}

func (g *Git) goToplevel() (string, error) {
	_, root, err := g.repo()
	return root, err
}

// goCommonDir reads where the Git directory is from the .git of the root: a
// directory, or a file that names one, which may name a common one.
func (g *Git) goCommonDir() (string, error) {
	_, root, err := g.repo()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, ".git")
	if data, err := os.ReadFile(dir); err == nil {
		target := strings.TrimSpace(strings.TrimPrefix(string(data), "gitdir:"))
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		dir = target
	}
	if data, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		common := strings.TrimSpace(string(data))
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		dir = common
	}
	return filepath.Clean(dir), nil
}

func (g *Git) goRemote(name string) string {
	repo, _, err := g.repo()
	if err != nil {
		return ""
	}
	remote, err := repo.Remote(name)
	if err != nil || len(remote.Config().URLs) == 0 {
		return ""
	}
	return remote.Config().URLs[0]
}

func (g *Git) goHead() (string, error) {
	repo, _, err := g.repo()
	if err != nil {
		return "", err
	}
	head, err := repo.Head()
	if err != nil {
		return "", err
	}
	return head.Hash().String(), nil
}

func (g *Git) goResolveCommit(rev string) (string, error) {
	repo, _, err := g.repo()
	if err != nil {
		return "", err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return "", err
	}
	if _, err := repo.CommitObject(*hash); err != nil {
		return "", err
	}
	return hash.String(), nil
}

func (g *Git) goBranch() (string, error) {
	repo, _, err := g.repo()
	if err != nil {
		return "", err
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return "", err
	}
	if head.Type() == plumbing.SymbolicReference {
		return head.Target().Short(), nil
	}
	return headRef, nil
}

func (g *Git) goStatus(paths []string) ([]Entry, error) {
	repo, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	status, err := wt.Status()
	if err != nil {
		return nil, err
	}
	paths = g.rooted(root, paths)
	var entries []Entry
	for name, st := range status {
		if st.Staging == gogit.Unmodified && st.Worktree == gogit.Unmodified || !within(name, paths) {
			continue
		}
		entries = append(entries, Entry{X: byte(st.Staging), Y: byte(st.Worktree), Path: name, From: st.Extra})
	}
	// git lists the files it does not track after the others.
	sort.Slice(entries, func(i, j int) bool {
		if a, b := entries[i].X == '?', entries[j].X == '?'; a != b {
			return b
		}
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

func (g *Git) goUntracked(paths []string) ([]string, error) {
	entries, err := g.goStatus(paths)
	if err != nil {
		return nil, err
	}
	_, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if e.X == '?' {
			files = append(files, g.fromDir(root, e.Path))
		}
	}
	return files, nil
}

func (g *Git) goFiles() ([]string, error) {
	repo, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range idx.Entries {
		files = append(files, g.fromDir(root, e.Name))
	}
	untracked, err := g.goUntracked(nil)
	if err != nil {
		return nil, err
	}
	files = append(files, untracked...)
	slices.Sort(files)
	return slices.Compact(files), nil
}

// side is one end of a diff: the version of each file, and how to read it.
type side struct {
	files map[string]Blob
	read  func(name string, v Blob) ([]byte, error)
}

// Blob is a file in a tree, the index or the working tree: its content and
// mode.
type Blob struct {
	Hash plumbing.Hash
	Mode filemode.FileMode
}

func treeSide(repo *gogit.Repository, tree *object.Tree) (side, error) {
	files := map[string]Blob{}
	if tree != nil {
		err := tree.Files().ForEach(func(f *object.File) error {
			files[f.Name] = Blob{f.Hash, f.Mode}
			return nil
		})
		if err != nil {
			return side{}, err
		}
	}
	return side{files: files, read: blobReader(repo)}, nil
}

func blobReader(repo *gogit.Repository) func(string, Blob) ([]byte, error) {
	return func(_ string, v Blob) ([]byte, error) {
		blob, err := repo.BlobObject(v.Hash)
		if err != nil {
			return nil, err
		}
		r, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(r)
		return data, errors.Join(err, r.Close())
	}
}

func indexSide(repo *gogit.Repository) (side, *index.Index, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return side{}, nil, err
	}
	files := make(map[string]Blob, len(idx.Entries))
	for _, e := range idx.Entries {
		files[e.Name] = Blob{e.Hash, e.Mode}
	}
	return side{files: files, read: blobReader(repo)}, idx, nil
}

// worktreeSide is the working tree's version of names, read from disk.
func worktreeSide(root string, names []string) side {
	files := map[string]Blob{}
	for _, name := range names {
		if v, ok := diskVersion(root, name); ok {
			files[name] = v
		}
	}
	return side{files: files, read: func(name string, _ Blob) ([]byte, error) {
		return readDisk(root, name)
	}}
}

func readDisk(root, name string) ([]byte, error) {
	full := filepath.Join(root, filepath.FromSlash(name))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(full)
		return []byte(filepath.ToSlash(target)), err
	}
	return os.ReadFile(full)
}

func diskVersion(root, name string) (Blob, bool) {
	full := filepath.Join(root, filepath.FromSlash(name))
	info, err := os.Lstat(full)
	if err != nil || info.IsDir() {
		return Blob{}, false
	}
	data, err := readDisk(root, name)
	if err != nil {
		return Blob{}, false
	}
	mode := filemode.Regular
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		mode = filemode.Symlink
	case info.Mode()&0o111 != 0:
		mode = filemode.Executable
	}
	return Blob{plumbing.ComputeHash(plumbing.BlobObject, data), mode}, true
}

func headTree(repo *gogit.Repository) (*object.Tree, error) {
	head, err := repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	return commit.Tree()
}

func revisionCommit(repo *gogit.Repository, ref string) (*object.Commit, error) {
	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, err
	}
	return repo.CommitObject(*hash)
}

func revisionTree(repo *gogit.Repository, ref string) (*object.Tree, error) {
	commit, err := revisionCommit(repo, ref)
	if err != nil {
		return nil, err
	}
	return commit.Tree()
}

func rangeSides(repo *gogit.Repository, ref string) (side, side, error) {
	fromRef, toRef, threeDots := strings.Cut(ref, "...")
	if !threeDots {
		fromRef, toRef, _ = strings.Cut(ref, "..")
	}
	fromRef = cmp.Or(fromRef, headRef)
	toRef = cmp.Or(toRef, headRef)
	if strings.Contains(fromRef, "..") || strings.Contains(toRef, "..") {
		return side{}, side{}, fmt.Errorf("invalid diff range %q", ref)
	}
	fromCommit, err := revisionCommit(repo, fromRef)
	if err != nil {
		return side{}, side{}, err
	}
	toCommit, err := revisionCommit(repo, toRef)
	if err != nil {
		return side{}, side{}, err
	}
	var fromTree *object.Tree
	if threeDots {
		bases, err := fromCommit.MergeBase(toCommit)
		if err != nil {
			return side{}, side{}, err
		}
		if len(bases) > 0 {
			if fromTree, err = bases[0].Tree(); err != nil {
				return side{}, side{}, err
			}
		}
	} else if fromTree, err = fromCommit.Tree(); err != nil {
		return side{}, side{}, err
	}
	toTree, err := toCommit.Tree()
	if err != nil {
		return side{}, side{}, err
	}
	from, err := treeSide(repo, fromTree)
	if err != nil {
		return side{}, side{}, err
	}
	to, err := treeSide(repo, toTree)
	if err != nil {
		return side{}, side{}, err
	}
	return from, to, nil
}

// sides are the two ends of the diff opts describe.
func (g *Git) sides(opts DiffOptions) (*gogit.Repository, side, side, []string, error) {
	repo, root, err := g.repo()
	if err != nil {
		return nil, side{}, side{}, nil, err
	}
	paths := g.rooted(root, opts.Paths)
	if !opts.Cached && strings.Contains(opts.From, "..") {
		from, to, err := rangeSides(repo, opts.From)
		if err != nil {
			return nil, side{}, side{}, nil, err
		}
		return repo, from, to, paths, nil
	}
	if opts.Cached {
		tree, err := headTree(repo)
		if opts.From != "" && err == nil {
			tree, err = revisionTree(repo, opts.From)
		}
		if err != nil {
			return nil, side{}, side{}, nil, err
		}
		from, err := treeSide(repo, tree)
		if err != nil {
			return nil, side{}, side{}, nil, err
		}
		to, _, err := indexSide(repo)
		return repo, from, to, paths, err
	}
	status, err := g.goStatus(opts.Paths)
	if err != nil {
		return nil, side{}, side{}, nil, err
	}
	var from side
	var names []string
	if opts.From == "" {
		from, _, err = indexSide(repo)
		for _, e := range status {
			if e.Y != ' ' && e.Y != '?' {
				names = append(names, e.Path)
			}
		}
	} else {
		var tree *object.Tree
		if tree, err = revisionTree(repo, opts.From); err == nil {
			from, err = treeSide(repo, tree)
		}
		var head *object.Tree
		if err == nil {
			head, err = headTree(repo)
		}
		if err == nil {
			var changes object.Changes
			if changes, err = object.DiffTree(head, tree); err == nil {
				for _, c := range changes {
					names = append(names, cmpName(c))
				}
			}
		}
		for _, e := range status {
			if e.X != '?' {
				names = append(names, e.Path)
			}
		}
	}
	if err != nil {
		return nil, side{}, side{}, nil, err
	}
	slices.Sort(names)
	names = slices.Compact(names)
	to := worktreeSide(root, names)
	// Only the names that may differ are compared.
	limited := map[string]Blob{}
	for _, name := range names {
		if v, ok := from.files[name]; ok {
			limited[name] = v
		}
	}
	from.files = limited
	return repo, from, to, paths, nil
}

func cmpName(c *object.Change) string {
	if c.To.Name != "" {
		return c.To.Name
	}
	return c.From.Name
}

func (g *Git) goPatches(opts DiffOptions) ([]filePatch, error) {
	_, from, to, paths, err := g.sides(opts)
	if err != nil {
		return nil, err
	}
	patches, err := diffSides(from, to, paths)
	if err != nil || !opts.Relative {
		return patches, err
	}
	_, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	kept := patches[:0]
	for _, fp := range patches {
		inside := true
		for _, f := range []*patchFile{fp.from, fp.to} {
			if f != nil {
				f.name = g.fromDir(root, f.name)
				inside = inside && !strings.HasPrefix(f.name, "../")
			}
		}
		if inside {
			kept = append(kept, fp)
		}
	}
	return kept, nil
}

func (g *Git) goDiff(opts DiffOptions) (string, error) {
	patches, err := g.goPatches(opts)
	if err != nil {
		return "", err
	}
	return encode(patches)
}

func (g *Git) goDiffStat(opts DiffOptions) ([]FileStat, error) {
	patches, err := g.goPatches(opts)
	if err != nil {
		return nil, err
	}
	return stats(patches), nil
}

func (g *Git) goLog(ref string, n int) ([]Commit, error) {
	repo, _, err := g.repo()
	if err != nil {
		return nil, err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, err
	}
	names := map[plumbing.Hash][]string{}
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}
	err = refs.ForEach(func(r *plumbing.Reference) error {
		if r.Type() == plumbing.HashReference && (r.Name().IsBranch() || r.Name().IsTag() || r.Name().IsRemote()) {
			target := r.Hash()
			if tag, err := repo.TagObject(target); err == nil {
				target = tag.Target
			}
			names[target] = append(names[target], r.Name().Short())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	iter, err := repo.Log(&gogit.LogOptions{From: *hash})
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var commits []Commit
	err = iter.ForEach(func(c *object.Commit) error {
		if len(commits) >= n {
			return storer.ErrStop
		}
		subject, _, _ := strings.Cut(c.Message, "\n")
		refs := names[c.Hash]
		slices.Sort(refs)
		commits = append(commits, Commit{Hash: c.Hash.String(), Subject: subject, Refs: refs})
		return nil
	})
	return commits, err
}

func (g *Git) goShow(ref string, stat bool, paths []string) (string, error) {
	repo, root, err := g.repo()
	if err != nil {
		return "", err
	}
	commit, patches, err := g.showPatches(repo, root, ref, paths)
	if err != nil {
		return "", err
	}
	var b base.TextBuffer
	b.Add(showHeader(commit))
	b.Add("\n")
	if stat {
		b.Add(StatText(stats(patches)))
		return b.String(), nil
	}
	text, err := encode(patches)
	b.Add(text)
	return b.String(), err
}

func (g *Git) goShowStat(ref string, paths []string) (string, []FileStat, error) {
	repo, root, err := g.repo()
	if err != nil {
		return "", nil, err
	}
	commit, patches, err := g.showPatches(repo, root, ref, paths)
	if err != nil {
		return "", nil, err
	}
	return showHeader(commit) + "\n", stats(patches), nil
}

func (g *Git) showPatches(repo *gogit.Repository, root, ref string, paths []string) (*object.Commit, []filePatch, error) {
	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, nil, err
	}
	commit, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, nil, err
	}
	var parentTree *object.Tree
	if parent, err := commit.Parent(0); err == nil {
		if parentTree, err = parent.Tree(); err != nil {
			return nil, nil, err
		}
	}
	from, err := treeSide(repo, parentTree)
	if err != nil {
		return nil, nil, err
	}
	to, err := treeSide(repo, tree)
	if err != nil {
		return nil, nil, err
	}
	patches, err := diffSides(from, to, g.rooted(root, paths))
	return commit, patches, err
}

func showHeader(commit *object.Commit) string {
	var b base.TextBuffer
	b.Addf("commit %s\nAuthor: %s <%s>\nDate:   %s\n\n", commit.Hash, commit.Author.Name, commit.Author.Email, commit.Author.When.Format("Mon Jan 2 15:04:05 2006 -0700"))
	for line := range strings.SplitSeq(strings.TrimRight(commit.Message, "\n"), "\n") {
		b.Add("    ", line, "\n")
	}
	return b.String()
}

func (g *Git) goFileAt(rev, name string) ([]byte, error) {
	repo, root, err := g.repo()
	if err != nil {
		return nil, err
	}
	tree, err := revisionTree(repo, rev)
	if err != nil {
		return nil, err
	}
	file, err := tree.File(g.rooted(root, []string{name})[0])
	if err != nil {
		return nil, err
	}
	content, err := file.Contents()
	return []byte(content), err
}

func (g *Git) goAdd(paths []string) error {
	repo, root, err := g.repo()
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	for _, name := range g.rooted(root, paths) {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); errors.Is(err, os.ErrNotExist) {
			if _, err := wt.Remove(name); err != nil && !errors.Is(err, index.ErrEntryNotFound) {
				return err
			}
			continue
		}
		if err := wt.AddWithOptions(&gogit.AddOptions{Path: name}); err != nil {
			return err
		}
	}
	return nil
}

func (g *Git) goInit() error {
	_, err := gogit.PlainInit(g.Dir, false)
	return err
}

// signature is who commits, from the environment or Git's configuration.
func (g *Git) signature(repo *gogit.Repository) object.Signature {
	sig := object.Signature{Name: UnnamedAuthor, Email: unnamedEmail, When: time.Now()}
	if cfg, err := repo.ConfigScoped(config.GlobalScope); err == nil {
		if cfg.User.Name != "" {
			sig.Name = cfg.User.Name
		}
		if cfg.User.Email != "" {
			sig.Email = cfg.User.Email
		}
	}
	env := g.Env
	if env == nil {
		env = os.Environ()
	}
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		switch key {
		case "GIT_AUTHOR_NAME":
			sig.Name = value
		case "GIT_AUTHOR_EMAIL":
			sig.Email = value
		}
	}
	return sig
}

// goCommit commits paths as they are on disk on top of HEAD, leaving what
// else is staged as it was.
func (g *Git) goCommit(message string, paths []string) (string, error) {
	repo, root, err := g.repo()
	if err != nil {
		return "", err
	}
	tree, err := headTree(repo)
	if err != nil {
		return "", err
	}
	files := map[string]Blob{}
	if tree != nil {
		if err := tree.Files().ForEach(func(f *object.File) error {
			files[f.Name] = Blob{f.Hash, f.Mode}
			return nil
		}); err != nil {
			return "", err
		}
	}
	names := g.rooted(root, paths)
	for _, name := range names {
		data, err := readDisk(root, name)
		if errors.Is(err, os.ErrNotExist) {
			delete(files, name)
			continue
		}
		if err != nil {
			return "", err
		}
		v, _ := diskVersion(root, name)
		if _, err := WriteBlob(repo.Storer, data); err != nil {
			return "", err
		}
		files[name] = v
	}
	treeHash, err := WriteTree(repo.Storer, files)
	if err != nil {
		return "", err
	}
	sig := g.signature(repo)
	commit := &object.Commit{Author: sig, Committer: sig, Message: message, TreeHash: treeHash}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return "", err
	}
	if current, err := repo.Head(); err == nil {
		commit.ParentHashes = []plumbing.Hash{current.Hash()}
	}
	commitObject := repo.Storer.NewEncodedObject()
	if err := commit.Encode(commitObject); err != nil {
		return "", err
	}
	hash, err := repo.Storer.SetEncodedObject(commitObject)
	if err != nil {
		return "", err
	}
	name := plumbing.HEAD
	if head.Type() == plumbing.SymbolicReference {
		name = head.Target()
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(name, hash)); err != nil {
		return "", err
	}
	return hash.String(), g.restage(repo, root, names, files)
}

// restage makes the index agree with what was just committed for names.
func (g *Git) restage(repo *gogit.Repository, root string, names []string, files map[string]Blob) error {
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	for _, name := range names {
		v, ok := files[name]
		if !ok {
			if _, err := idx.Remove(name); err != nil && !errors.Is(err, index.ErrEntryNotFound) {
				return err
			}
			continue
		}
		entry, err := idx.Entry(name)
		if err != nil {
			entry = idx.Add(name)
		}
		entry.Hash, entry.Mode = v.Hash, v.Mode
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err == nil {
			entry.ModifiedAt, entry.Size = info.ModTime(), uint32(info.Size())
		}
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Name < idx.Entries[j].Name })
	return repo.Storer.SetIndex(idx)
}

// WriteBlob stores data as a blob.
func WriteBlob(s storer.EncodedObjectStorer, data []byte) (plumbing.Hash, error) {
	blob := s.NewEncodedObject()
	blob.SetType(plumbing.BlobObject)
	blob.SetSize(int64(len(data)))
	w, err := blob.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write(data); err != nil {
		return plumbing.ZeroHash, errors.Join(err, w.Close())
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return s.SetEncodedObject(blob)
}

// WriteTree stores the trees that hold files, by their paths from the root,
// and returns the top one.
func WriteTree(s storer.EncodedObjectStorer, files map[string]Blob) (plumbing.Hash, error) {
	type dir struct {
		entries []object.TreeEntry
		subdirs map[string]*dir
	}
	top := &dir{subdirs: map[string]*dir{}}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		parts := strings.Split(name, "/")
		d := top
		for _, part := range parts[:len(parts)-1] {
			next, ok := d.subdirs[part]
			if !ok {
				next = &dir{subdirs: map[string]*dir{}}
				d.subdirs[part] = next
			}
			d = next
		}
		v := files[name]
		d.entries = append(d.entries, object.TreeEntry{Name: parts[len(parts)-1], Mode: v.Mode, Hash: v.Hash})
	}
	var write func(d *dir) (plumbing.Hash, error)
	write = func(d *dir) (plumbing.Hash, error) {
		entries := slices.Clone(d.entries)
		for name, sub := range d.subdirs {
			hash, err := write(sub)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: hash})
		}
		// Git orders a directory as if its name ended in a slash.
		key := func(e object.TreeEntry) string {
			if e.Mode == filemode.Dir {
				return e.Name + "/"
			}
			return e.Name
		}
		sort.Slice(entries, func(i, j int) bool { return key(entries[i]) < key(entries[j]) })
		tree := &object.Tree{Entries: entries}
		encodedTree := s.NewEncodedObject()
		if err := tree.Encode(encodedTree); err != nil {
			return plumbing.ZeroHash, err
		}
		return s.SetEncodedObject(encodedTree)
	}
	return write(top)
}
