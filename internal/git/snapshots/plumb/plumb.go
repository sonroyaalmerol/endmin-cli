// Package plumb runs snapshot commands with the Go Git backend.
package plumb

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// Without the git program, the git commands of this package run here, on
// go-git: each one the package uses, and only those, with the environment
// variables it sets: GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, the object
// directories and who commits when.

var errPlumbUnknown = errors.New("snapshots: this git command has no go-git form")

// plumb is one git command run on go-git.
type plumb struct {
	ctx      context.Context
	cwd      string
	stdin    []byte
	env      map[string]string
	config   map[string]string
	gitDir   string // HEAD and the index
	common   string // the other refs and the config
	workTree string
	index    string
	objects  *objects
	refs     storer.ReferenceStorer
}

func Run(ctx context.Context, dir string, stdin []byte, env, args []string) ([]byte, error) {
	p := &plumb{ctx: ctx, cwd: dir, stdin: stdin, env: map[string]string{}, config: map[string]string{}}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			p.env[k] = v
		}
	}
	for len(args) >= 2 && args[0] == "-c" {
		k, v, _ := strings.Cut(args[1], "=")
		p.config[strings.ToLower(k)] = v
		args = args[2:]
	}
	if len(args) == 0 {
		return nil, errPlumbUnknown
	}
	// git var and init need no repository.
	if err := p.open(); err != nil && args[0] != "init" && args[0] != "var" {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	out, err := p.run(args[0], args[1:])
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func (p *plumb) abs(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(p.cwd, path)
}

// open finds the repository and its objects, from the environment or by
// looking up from the directory, as git does.
func (p *plumb) open() error {
	if dir := p.env["GIT_DIR"]; dir != "" {
		p.gitDir = p.abs(dir)
		p.common = p.gitDir
		p.workTree = p.abs(p.env["GIT_WORK_TREE"])
		if p.workTree == "" {
			p.workTree = p.cwd
		}
	} else {
		root, gitDir, common, err := discover(p.cwd)
		if err != nil {
			return err
		}
		p.workTree, p.gitDir, p.common = root, gitDir, common
	}
	p.index = p.abs(p.env["GIT_INDEX_FILE"])
	if p.index == "" {
		p.index = filepath.Join(p.gitDir, "index")
	}
	objectDir := p.abs(p.env["GIT_OBJECT_DIRECTORY"])
	if objectDir == "" {
		objectDir = filepath.Join(p.common, "objects")
	}
	var alternates []string
	if list := p.env["GIT_ALTERNATE_OBJECT_DIRECTORIES"]; list != "" {
		alternates = filepath.SplitList(list)
	}
	p.objects = openObjects(objectDir, alternates)
	p.refs = filesystem.NewStorage(osfs.New(p.common), cache.NewObjectLRUDefault())
	return nil
}

// discover finds the repository that holds dir: its working tree, its Git
// directory and the one that has its refs.
func discover(dir string) (root, gitDir, common string, err error) {
	for at, previous := dir, ""; at != previous; previous, at = at, filepath.Dir(at) {
		dotGit := filepath.Join(at, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			gitDir = dotGit
			if info.IsDir() {
				if _, err := os.Stat(filepath.Join(dotGit, "HEAD")); errors.Is(err, os.ErrNotExist) {
					continue
				} else if err != nil {
					return "", "", "", err
				}
			} else {
				data, err := os.ReadFile(dotGit)
				if err != nil {
					return "", "", "", err
				}
				gitDir = strings.TrimSpace(strings.TrimPrefix(string(data), "gitdir:"))
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(at, gitDir)
				}
			}
			common = gitDir
			if data, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
				common = strings.TrimSpace(string(data))
				if !filepath.IsAbs(common) {
					common = filepath.Join(gitDir, common)
				}
			}
			return at, filepath.Clean(gitDir), filepath.Clean(common), nil
		}
	}
	return "", "", "", fmt.Errorf("not a git repository: %s", dir)
}

// objects keeps new objects in one directory and finds them there or in the
// directories it borrows from.
type objects struct {
	write *filesystem.Storage
	read  []*filesystem.Storage
	dirs  []string // of read
}

// storageOf is the storage of an objects directory.
func storageOf(objectDir string) *filesystem.Storage {
	return filesystem.NewStorage(osfs.New(filepath.Dir(objectDir)), cache.NewObjectLRUDefault())
}

func openObjects(objectDir string, more []string) *objects {
	o := &objects{write: storageOf(objectDir), dirs: []string{objectDir}}
	o.read = append(o.read, o.write)
	dirs := append([]string(nil), more...)
	if data, err := os.ReadFile(filepath.Join(objectDir, "info", "alternates")); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				if !filepath.IsAbs(line) {
					line = filepath.Join(objectDir, line)
				}
				dirs = append(dirs, filepath.FromSlash(line))
			}
		}
	}
	for _, dir := range dirs {
		o.read = append(o.read, storageOf(dir))
		o.dirs = append(o.dirs, dir)
	}
	return o
}

func (o *objects) NewEncodedObject() plumbing.EncodedObject { return o.write.NewEncodedObject() }

func (o *objects) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	if o.HasEncodedObject(obj.Hash()) == nil {
		return obj.Hash(), nil
	}
	return o.write.SetEncodedObject(obj)
}

func (o *objects) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	for _, s := range o.read {
		if encoded, err := s.EncodedObject(t, h); err == nil {
			return encoded, nil
		}
	}
	return nil, plumbing.ErrObjectNotFound
}

func (o *objects) IterEncodedObjects(t plumbing.ObjectType) (storer.EncodedObjectIter, error) {
	return o.write.IterEncodedObjects(t)
}

func (o *objects) HasEncodedObject(h plumbing.Hash) error {
	for _, s := range o.read {
		if s.HasEncodedObject(h) == nil {
			return nil
		}
	}
	return plumbing.ErrObjectNotFound
}

func (o *objects) EncodedObjectSize(h plumbing.Hash) (int64, error) {
	for _, s := range o.read {
		if size, err := s.EncodedObjectSize(h); err == nil {
			return size, nil
		}
	}
	return 0, plumbing.ErrObjectNotFound
}

func (o *objects) AddAlternate(string) error { return nil }

func (o *objects) blob(h plumbing.Hash) ([]byte, error) {
	encodedBlob, err := o.EncodedObject(plumbing.BlobObject, h)
	if err != nil {
		return nil, err
	}
	r, err := encodedBlob.Reader()
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(r)
	return data, errors.Join(err, r.Close())
}

// head is what the HEAD file says: a ref, or a commit when it is detached.
func (p *plumb) head() (ref string, commit plumbing.Hash, err error) {
	data, err := os.ReadFile(filepath.Join(p.gitDir, "HEAD"))
	if err != nil {
		return "", plumbing.ZeroHash, err
	}
	text := strings.TrimSpace(string(data))
	if target, ok := strings.CutPrefix(text, "ref: "); ok {
		r, err := p.refs.Reference(plumbing.ReferenceName(target))
		if err != nil {
			return target, plumbing.ZeroHash, nil
		}
		return target, r.Hash(), nil
	}
	return "", plumbing.NewHash(text), nil
}

// resolve finds what a revision names: HEAD, a ref, an object name, with
// ^{commit} or ^{tree} after it.
func (p *plumb) resolve(rev string) (plumbing.Hash, error) {
	peel := ""
	for stripped := true; stripped; {
		stripped = false
		for _, suffix := range []string{"^{commit}", "^{tree}"} {
			if base, ok := strings.CutSuffix(rev, suffix); ok {
				rev, stripped = base, true
				if peel == "" {
					peel = suffix
				}
			}
		}
	}
	var hash plumbing.Hash
	switch {
	case rev == "HEAD":
		_, commit, err := p.head()
		if err != nil || commit.IsZero() {
			return plumbing.ZeroHash, fmt.Errorf("unknown revision %s", rev)
		}
		hash = commit
	case plumbing.IsHash(rev):
		hash = plumbing.NewHash(rev)
	default:
		found := false
		for _, name := range []string{rev, "refs/" + rev, "refs/heads/" + rev, "refs/tags/" + rev} {
			if r, err := p.refs.Reference(plumbing.ReferenceName(name)); err == nil {
				hash, found = r.Hash(), true
				break
			}
		}
		if !found {
			return plumbing.ZeroHash, fmt.Errorf("unknown revision %s", rev)
		}
	}
	gitObject, err := p.objects.EncodedObject(plumbing.AnyObject, hash)
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("unknown revision %s", rev)
	}
	switch peel {
	case "^{commit}":
		if gitObject.Type() != plumbing.CommitObject {
			return plumbing.ZeroHash, fmt.Errorf("%s is no commit", rev)
		}
	case "^{tree}":
		if gitObject.Type() == plumbing.CommitObject {
			commit, err := object.DecodeCommit(p.objects, gitObject)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			return commit.TreeHash, nil
		}
		if gitObject.Type() != plumbing.TreeObject {
			return plumbing.ZeroHash, fmt.Errorf("%s is no tree", rev)
		}
	}
	return hash, nil
}

// tree is the tree a revision names, or a commit's.
func (p *plumb) tree(rev string) (*object.Tree, error) {
	hash, err := p.resolve(rev + "^{tree}")
	if err != nil {
		return nil, err
	}
	return object.GetTree(p.objects, hash)
}

// configValue is a setting from -c, the repository or the user's
// configuration.
func (p *plumb) configValue(section, key string) string {
	if v, ok := p.config[strings.ToLower(section+"."+key)]; ok {
		return v
	}
	var files []string
	if p.common != "" {
		files = append(files, filepath.Join(p.common, "config"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		files = append(files, filepath.Join(home, ".gitconfig"))
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".config")
		}
		files = append(files, filepath.Join(xdg, "git", "config"))
	}
	if global := p.env["GIT_CONFIG_GLOBAL"]; global != "" {
		files = append(files[:min(len(files), 1)], global)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		cfg := config.New()
		if config.NewDecoder(bytes.NewReader(data)).Decode(cfg) != nil {
			continue
		}
		if v := cfg.Section(section).Option(key); v != "" {
			return v
		}
	}
	return ""
}

// signature is who makes a commit, and when, from the environment as git
// reads it.
func (p *plumb) signature(who string) (object.Signature, error) {
	sig := object.Signature{Name: p.env["GIT_"+who+"_NAME"], Email: p.env["GIT_"+who+"_EMAIL"], When: time.Now()}
	if sig.Name == "" {
		sig.Name = p.configValue("user", "name")
	}
	if sig.Email == "" {
		sig.Email = p.configValue("user", "email")
	}
	if sig.Name == "" || sig.Email == "" {
		return sig, errors.New("who commits is not known: set user.name and user.email")
	}
	if date := p.env["GIT_"+who+"_DATE"]; date != "" {
		at, err := time.Parse(time.RFC3339, date)
		if err != nil {
			return sig, fmt.Errorf("unknown date %q", date)
		}
		sig.When = at
	}
	return sig, nil
}

// lines are what stdin holds, one by one.
func (p *plumb) lines() []string {
	var out []string
	scanner := bufio.NewScanner(bytes.NewReader(p.stdin))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		out = append(out, scanner.Text())
	}
	return out
}

// nulls are the NUL separated records of stdin.
func (p *plumb) nulls() []string {
	var out []string
	for record := range bytes.SplitSeq(p.stdin, []byte{0}) {
		if len(record) > 0 {
			out = append(out, string(record))
		}
	}
	return out
}
