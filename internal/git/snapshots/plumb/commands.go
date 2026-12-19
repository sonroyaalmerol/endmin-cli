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

// validRef says whether name may be a branch, by the rules of git
// check-ref-format.
func validRef(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") || strings.ContainsAny(name, " ~^:?*[\\\x7f") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, r := range name {
		if r < 0x20 {
			return false
		}
	}
	return true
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

func zero(id string) bool { return id != "" && strings.Trim(id, "0") == "" }

// setRef sets a ref, or with an empty value deletes it, when it holds old:
// "" checks nothing, all zeros that it is not there.
func (p *plumb) setRef(name, value, old string) error {
	ref := plumbing.ReferenceName(name)
	current, err := p.refs.Reference(ref)
	switch {
	case zero(old) && err == nil:
		return fmt.Errorf("%s exists already", name)
	case old != "" && !zero(old):
		want, rerr := p.resolve(old)
		if err != nil || rerr != nil || current.Hash() != want {
			return fmt.Errorf("%s is not at %s", name, old)
		}
	}
	if value == "" || zero(value) {
		return p.refs.RemoveReference(ref)
	}
	hash, err := p.resolve(value)
	if err != nil {
		return err
	}
	return p.refs.SetReference(plumbing.NewHashReference(ref, hash))
}

func (p *plumb) updateRef(args []string) error {
	var rest []string
	stdin, del := false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--stdin":
			stdin = true
		case "-d":
			del = true
		case "-m":
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	if stdin {
		for _, line := range p.lines() {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			var err error
			switch fields[0] {
			case "update":
				old := ""
				if len(fields) > 3 {
					old = fields[3]
				}
				err = p.setRef(fields[1], fields[2], old)
			case "create":
				err = p.setRef(fields[1], fields[2], strings.Repeat("0", 40))
			case "delete":
				old := ""
				if len(fields) > 2 {
					old = fields[2]
				}
				err = p.setRef(fields[1], "", old)
			default:
				err = fmt.Errorf("unknown update-ref command %q", fields[0])
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	switch {
	case del && len(rest) >= 1:
		old := ""
		if len(rest) > 1 {
			old = rest[1]
		}
		return p.setRef(rest[0], "", old)
	case len(rest) >= 2:
		old := ""
		if len(rest) > 2 {
			old = rest[2]
		}
		return p.setRef(rest[0], rest[1], old)
	}
	return fmt.Errorf("%w: update-ref %v", errPlumbUnknown, args)
}

func (p *plumb) commit(hash plumbing.Hash) (*object.Commit, error) {
	return object.GetCommit(p.objects, hash)
}

// reaches says whether the history of from has commit in it.
func (p *plumb) reaches(from, commit plumbing.Hash) bool {
	seen := map[plumbing.Hash]bool{}
	queue := []plumbing.Hash{from}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if at == commit {
			return true
		}
		if seen[at] {
			continue
		}
		seen[at] = true
		c, err := p.commit(at)
		if err != nil {
			continue
		}
		queue = append(queue, c.ParentHashes...)
	}
	return false
}

func (p *plumb) forEachRef(args []string) ([]byte, error) {
	format, count, descending := "%(objectname) %(objecttype)\t%(refname)", -1, false
	var contains plumbing.Hash
	var patterns []string
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--format="):
			format = strings.TrimPrefix(arg, "--format=")
		case strings.HasPrefix(arg, "--count="):
			n, err := strconv.Atoi(strings.TrimPrefix(arg, "--count="))
			if err != nil {
				return nil, err
			}
			count = n
		case arg == "--sort=-refname":
			descending = true
		case strings.HasPrefix(arg, "--sort="):
		case strings.HasPrefix(arg, "--contains="):
			hash, err := p.resolve(strings.TrimPrefix(arg, "--contains="))
			if err != nil {
				return nil, err
			}
			contains = hash
		default:
			patterns = append(patterns, arg)
		}
	}
	iter, err := p.refs.IterReferences()
	if err != nil {
		return nil, err
	}
	var refs []*plumbing.Reference
	err = iter.ForEach(func(r *plumbing.Reference) error {
		if r.Type() != plumbing.HashReference {
			return nil
		}
		name := r.Name().String()
		if len(patterns) > 0 && !slices.ContainsFunc(patterns, func(pattern string) bool {
			return name == pattern || strings.HasPrefix(name, strings.TrimSuffix(pattern, "/")+"/")
		}) {
			return nil
		}
		if !contains.IsZero() && !p.reaches(r.Hash(), contains) {
			return nil
		}
		refs = append(refs, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool {
		if descending {
			return refs[i].Name() > refs[j].Name()
		}
		return refs[i].Name() < refs[j].Name()
	})
	if count >= 0 && len(refs) > count {
		refs = refs[:count]
	}
	var out base.TextBuffer
	for _, r := range refs {
		line, err := p.formatRef(format, r)
		if err != nil {
			return nil, err
		}
		out.Add(line, "\n")
	}
	return []byte(out.String()), nil
}

func (p *plumb) formatRef(format string, r *plumbing.Reference) (string, error) {
	var c *object.Commit
	commit := func() (*object.Commit, error) {
		if c == nil {
			var err error
			c, err = p.commit(r.Hash())
			return c, err
		}
		return c, nil
	}
	var b base.TextBuffer
	for len(format) > 0 {
		start := strings.Index(format, "%")
		if start < 0 {
			b.Add(format)
			break
		}
		b.Add(format[:start])
		format = format[start:]
		if strings.HasPrefix(format, "%00") {
			b.Add("\x00")
			format = format[3:]
			continue
		}
		end := strings.Index(format, ")")
		if !strings.HasPrefix(format, "%(") || end < 0 {
			b.Add("%")
			format = format[1:]
			continue
		}
		atom := format[2:end]
		format = format[end+1:]
		switch atom {
		case "refname":
			b.Add(r.Name().String())
		case "refname:short":
			b.Add(r.Name().Short())
		case "objectname":
			b.Add(r.Hash().String())
		case "tree", "parent", "contents":
			c, err := commit()
			if err != nil {
				return "", err
			}
			switch atom {
			case "tree":
				b.Add(c.TreeHash.String())
			case "parent":
				for i, parent := range c.ParentHashes {
					if i > 0 {
						b.Add(" ")
					}
					b.Add(parent.String())
				}
			default:
				b.Add(c.Message)
			}
		default:
			return "", fmt.Errorf("%w: for-each-ref %%(%s)", errPlumbUnknown, atom)
		}
	}
	return b.String(), nil
}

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

func (p *plumb) mergeBase(args []string) error {
	_, rest := split(args)
	if len(rest) != 2 || !slices.Contains(args, "--is-ancestor") {
		return fmt.Errorf("%w: merge-base %v", errPlumbUnknown, args)
	}
	old, err := p.resolve(rest[0])
	if err != nil {
		return err
	}
	recent, err := p.resolve(rest[1])
	if err != nil {
		return err
	}
	if !p.reaches(recent, old) {
		return errors.New("not an ancestor")
	}
	return nil
}

func (p *plumb) log(args []string) ([]byte, error) {
	flags, rest := split(args)
	if flags["--format"] != "%h %s" || len(rest) != 1 {
		return nil, fmt.Errorf("%w: log %v", errPlumbUnknown, args)
	}
	stop := map[plumbing.Hash]bool{}
	tip := rest[0]
	if from, to, ok := strings.Cut(tip, ".."); ok {
		tip = to
		hash, err := p.resolve(from)
		if err != nil {
			return nil, err
		}
		queue := []plumbing.Hash{hash}
		for len(queue) > 0 {
			at := queue[0]
			queue = queue[1:]
			if stop[at] {
				continue
			}
			stop[at] = true
			if c, err := p.commit(at); err == nil {
				queue = append(queue, c.ParentHashes...)
			}
		}
	}
	hash, err := p.resolve(tip)
	if err != nil {
		return nil, err
	}
	var out base.TextBuffer
	seen := map[plumbing.Hash]bool{}
	queue := []plumbing.Hash{hash}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if stop[at] || seen[at] {
			continue
		}
		seen[at] = true
		c, err := p.commit(at)
		if err != nil {
			return nil, err
		}
		subject, _, _ := strings.Cut(c.Message, "\n")
		out.Addf("%s %s\n", c.Hash.String()[:7], subject)
		queue = append(queue, c.ParentHashes...)
	}
	return []byte(out.String()), nil
}

func (p *plumb) ident(args []string) ([]byte, error) {
	if len(args) != 1 || args[0] != "GIT_AUTHOR_IDENT" {
		return nil, fmt.Errorf("%w: var %v", errPlumbUnknown, args)
	}
	sig, err := p.signature("AUTHOR")
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("%s <%s> %d %s\n", sig.Name, sig.Email, sig.When.Unix(), sig.When.Format("-0700"))), nil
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

var _ storer.EncodedObjectStorer = (*objects)(nil)
