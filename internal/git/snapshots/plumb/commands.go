package plumb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

// emptyTree is the name of the tree with nothing in it.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

func (p *plumb) run(name string, args []string) ([]byte, error) {
	switch name {
	case "rev-parse":
		return p.revParse(args)
	case "init":
		return nil, p.init(args)
	case "ls-files":
		return p.lsFiles(args)
	case "update-index":
		return nil, p.updateIndex(args)
	case "write-tree":
		return p.writeTree()
	case "read-tree":
		return nil, p.readTree(args)
	case "commit-tree":
		return p.commitTree(args)
	case "update-ref":
		return nil, p.updateRef(args)
	case "for-each-ref":
		return p.forEachRef(args)
	case "diff-tree":
		return p.diffTree(args)
	case "ls-tree":
		return p.lsTree(args)
	case "cat-file":
		return p.catFile(args)
	case "mktree":
		return p.mktree()
	case "symbolic-ref":
		ref, _, err := p.head()
		if err != nil || ref == "" {
			return nil, errors.New("HEAD is not a symbolic ref")
		}
		return []byte(ref + "\n"), nil
	case "merge-base":
		return nil, p.mergeBase(args)
	case "log":
		return p.log(args)
	case "var":
		return p.ident(args)
	case "fetch":
		return nil, p.fetch(args)
	case "reset":
		return nil, p.reset()
	case "worktree":
		return nil, p.worktree(args)
	case "repack":
		return nil, nil
	case "prune":
		return nil, p.prune(args)
	}
	return nil, fmt.Errorf("%w: %s", errPlumbUnknown, name)
}

// split parts args into flags, with their values, and the others.
func split(args []string) (flags map[string]string, rest []string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, arg)
			continue
		}
		k, v, _ := strings.Cut(arg, "=")
		flags[k] = v
	}
	return flags, rest
}

func (p *plumb) revParse(args []string) ([]byte, error) {
	flags, rest := split(args)
	if _, ok := flags["--verify"]; ok {
		if len(rest) != 1 {
			return nil, errors.New("rev-parse --verify needs one revision")
		}
		hash, err := p.resolve(rest[0])
		if err != nil {
			return nil, err
		}
		return []byte(hash.String() + "\n"), nil
	}
	var b base.TextBuffer
	for _, arg := range args {
		switch arg {
		case "--show-toplevel":
			b.Add(p.workTree, "\n")
		case "--absolute-git-dir":
			b.Add(p.gitDir, "\n")
		case "--git-common-dir":
			b.Add(p.common, "\n")
		case "--show-object-format":
			b.Add("sha1\n")
		}
	}
	return []byte(b.String()), nil
}

func (p *plumb) init(args []string) error {
	flags, rest := split(args)
	dir := p.cwd
	if len(rest) > 0 {
		dir = p.abs(rest[0])
	}
	if format, ok := flags["--object-format"]; ok && format != "sha1" {
		return fmt.Errorf("go-git keeps only sha1 objects, not %s", format)
	}
	gitDir, bare := filepath.Join(dir, ".git"), false
	if _, ok := flags["--bare"]; ok {
		gitDir, bare = dir, true
	}
	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); err == nil {
		return nil
	}
	for _, sub := range []string{"objects/info", "objects/pack", "refs/heads", "refs/tags", "info"} {
		if err := os.MkdirAll(filepath.Join(gitDir, filepath.FromSlash(sub)), 0o755); err != nil {
			return err
		}
	}
	branch := "master"
	p.common = gitDir
	if name := p.configValue("init", "defaultBranch"); name != "" {
		branch = name
	}
	if !validRef(branch) {
		return fmt.Errorf("invalid initial branch name: %q", branch)
	}
	config := fmt.Sprintf("[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = %t\n", bare)
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(config), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644)
}

// literal is a path of a pathspec, which may say it is literal.
func literal(spec string) string {
	return strings.TrimPrefix(spec, ":(literal)")
}

func (p *plumb) lsFiles(args []string) ([]byte, error) {
	flags, rest := split(args)
	has := func(flag string) bool { _, ok := flags[flag]; return ok }
	idx, err := p.readIndex()
	if err != nil {
		return nil, err
	}
	var specs []string
	for _, spec := range rest {
		specs = append(specs, literal(spec))
	}
	inSpec := func(name string) bool {
		if len(specs) == 0 {
			return true
		}
		for _, spec := range specs {
			if name == spec || strings.HasPrefix(name, strings.TrimSuffix(spec, "/")+"/") {
				return true
			}
		}
		return false
	}
	var out []byte
	add := func(name string) { out = append(append(out, name...), 0) }
	tracked := make(map[string]bool, len(idx.Entries))
	for _, e := range idx.Entries {
		tracked[e.Name] = true
	}
	if has("--others") {
		var names []string
		err := p.walk(tracked, has("--exclude-standard"), has("--ignored"), has("--directory"), func(name string) {
			if inSpec(strings.TrimSuffix(name, "/")) {
				names = append(names, name)
			}
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(names)
		for _, name := range names {
			add(name)
		}
	}
	for _, e := range idx.Entries {
		if !inSpec(e.Name) {
			continue
		}
		switch {
		case has("--cached"):
			add(e.Name)
		case has("--modified") && p.changed(e):
			add(e.Name)
		case has("--deleted"):
			if _, err := os.Lstat(p.path(e.Name)); err != nil {
				add(e.Name)
			}
		}
	}
	return out, nil
}

// removeUnder takes out of idx the entries that a file at name would replace:
// a file where name has a directory, and what is in a directory name.
func removeUnder(idx *index.Index, name string) {
	idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool {
		return strings.HasPrefix(e.Name, name+"/") || strings.HasPrefix(name, e.Name+"/")
	})
}

func setEntry(idx *index.Index, name string, blob git.Blob, info os.FileInfo) {
	removeUnder(idx, name)
	entry, err := idx.Entry(name)
	if err != nil {
		entry = &index.Entry{Name: name}
		idx.Entries = append(idx.Entries, entry)
	}
	entry.Hash, entry.Mode = blob.Hash, blob.Mode
	entry.ModifiedAt, entry.CreatedAt, entry.Size = time.Time{}, time.Time{}, 0
	if info != nil {
		stamp(entry, info)
	}
}

func dropEntry(idx *index.Index, name string) {
	idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool { return e.Name == name })
}

func (p *plumb) updateIndex(args []string) error {
	flags, _ := split(args)
	has := func(flag string) bool { _, ok := flags[flag]; return ok }
	if has("--refresh") {
		return nil
	}
	idx, err := p.readIndex()
	if err != nil {
		return err
	}
	switch {
	case has("--index-info"):
		for _, record := range p.nulls() {
			header, name, ok := strings.Cut(record, "\t")
			fields := strings.Fields(header)
			if !ok || len(fields) < 2 {
				return fmt.Errorf("unexpected index info %q", record)
			}
			id := fields[1]
			if len(fields) == 3 && !plumbing.IsHash(fields[1]) {
				id = fields[2]
			}
			mode, err := strconv.ParseUint(fields[0], 8, 32)
			if err != nil {
				return err
			}
			if mode == 0 {
				dropEntry(idx, name)
				continue
			}
			setEntry(idx, name, git.Blob{Hash: plumbing.NewHash(id), Mode: filemode.FileMode(mode)}, nil)
		}
	case has("--force-remove"):
		for _, name := range p.nulls() {
			dropEntry(idx, name)
		}
	case has("--stdin"):
		for _, name := range p.nulls() {
			blob, info, err := p.disk(name, true)
			if errors.Is(err, os.ErrNotExist) {
				dropEntry(idx, name)
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			setEntry(idx, name, blob, info)
		}
	default:
		return fmt.Errorf("%w: update-index %v", errPlumbUnknown, args)
	}
	return p.writeIndex(idx)
}

func (p *plumb) writeTree() ([]byte, error) {
	idx, err := p.readIndex()
	if err != nil {
		return nil, err
	}
	files := make(map[string]git.Blob, len(idx.Entries))
	for _, e := range idx.Entries {
		files[e.Name] = git.Blob{Hash: e.Hash, Mode: e.Mode}
	}
	hash, err := git.WriteTree(p.objects, files)
	if err != nil {
		return nil, err
	}
	return []byte(hash.String() + "\n"), nil
}

// files are the blobs of a tree by their paths.
func (p *plumb) files(rev string) (map[string]git.Blob, error) {
	files := map[string]git.Blob{}
	if rev == emptyTree {
		return files, nil
	}
	tree, err := p.tree(rev)
	if err != nil {
		return nil, err
	}
	// Not object.TreeWalker: it refuses names git takes, such as ones with
	// a tab or a line break.
	var walk func(t *object.Tree, prefix string) error
	walk = func(t *object.Tree, prefix string) error {
		for _, entry := range t.Entries {
			name := prefix + entry.Name
			if entry.Mode != filemode.Dir {
				files[name] = git.Blob{Hash: entry.Hash, Mode: entry.Mode}
				continue
			}
			sub, err := object.GetTree(p.objects, entry.Hash)
			if err != nil {
				return err
			}
			if err := walk(sub, name+"/"); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(tree, ""); err != nil {
		return nil, err
	}
	return files, nil
}

func (p *plumb) readTree(args []string) error {
	flags, rest := split(args)
	has := func(flag string) bool { _, ok := flags[flag]; return ok }
	if has("--empty") {
		return p.writeIndex(&index.Index{Version: 2})
	}
	if has("-m") {
		if len(rest) != 2 {
			return fmt.Errorf("%w: read-tree %v", errPlumbUnknown, args)
		}
		return p.switchTree(rest[0], rest[1], has("--dry-run"))
	}
	if len(rest) != 1 {
		return fmt.Errorf("%w: read-tree %v", errPlumbUnknown, args)
	}
	files, err := p.files(rest[0])
	if err != nil {
		return err
	}
	idx := &index.Index{Version: 2}
	for name, blob := range files {
		idx.Entries = append(idx.Entries, &index.Entry{Name: name, Hash: blob.Hash, Mode: blob.Mode})
	}
	return p.writeIndex(idx)
}

// switchTree is read-tree -m -u from to: the files that differ between the
// two become as to has them, after checking that each is as from has it.
func (p *plumb) switchTree(fromRev, toRev string, dry bool) error {
	from, err := p.files(fromRev)
	if err != nil {
		return err
	}
	to, err := p.files(toRev)
	if err != nil {
		return err
	}
	idx, err := p.readIndex()
	if err != nil {
		return err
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
	for _, name := range names {
		was, had := from[name]
		blob, _, err := p.disk(name, false)
		switch {
		case !had && err == nil:
			return fmt.Errorf("untracked working tree file '%s' would be overwritten", name)
		case had && (err != nil || blob != was):
			return fmt.Errorf("entry '%s' not uptodate. Cannot merge", name)
		}
	}
	if dry {
		return nil
	}
	for _, name := range names {
		full := p.path(name)
		blob, keep := to[name]
		if !keep {
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			for dir := filepath.Dir(full); dir != p.workTree && len(dir) > len(p.workTree); dir = filepath.Dir(dir) {
				if os.Remove(dir) != nil {
					break
				}
			}
			dropEntry(idx, name)
			continue
		}
		data, err := p.objects.blob(blob.Hash)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		switch blob.Mode {
		case filemode.Symlink:
			err = os.Symlink(filepath.FromSlash(string(data)), full)
		case filemode.Executable:
			err = os.WriteFile(full, data, 0o755)
		default:
			err = os.WriteFile(full, data, 0o644)
		}
		if err != nil {
			return err
		}
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		setEntry(idx, name, blob, info)
	}
	return p.writeIndex(idx)
}

func (p *plumb) commitTree(args []string) ([]byte, error) {
	commit := &object.Commit{}
	var tree string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-m":
			i++
			commit.Message += args[i] + "\n"
		case "-F":
			i++
			commit.Message += string(p.stdin)
		case "-p":
			i++
			hash, err := p.resolve(args[i])
			if err != nil {
				return nil, err
			}
			commit.ParentHashes = append(commit.ParentHashes, hash)
		default:
			tree = args[i]
		}
	}
	hash, err := p.resolve(tree + "^{tree}")
	if err != nil {
		return nil, err
	}
	commit.TreeHash = hash
	if commit.Author, err = p.signature("AUTHOR"); err != nil {
		return nil, err
	}
	if commit.Committer, err = p.signature("COMMITTER"); err != nil {
		return nil, err
	}
	commitObject := p.objects.NewEncodedObject()
	if err := commit.Encode(commitObject); err != nil {
		return nil, err
	}
	stored, err := p.objects.SetEncodedObject(commitObject)
	if err != nil {
		return nil, err
	}
	return []byte(stored.String() + "\n"), nil
}

var _ storer.EncodedObjectStorer = (*objects)(nil)
