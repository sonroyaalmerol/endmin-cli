// Package snapshots keeps a project's files as they were, so that what a model
// changed can be shown and undone. It keeps them in a Git repository of its
// own in the agent directory; the project's .git is read and never written.
package snapshots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	dirName   = "snapshots"
	filesName = "files.git"
	headName  = "head.git"
	// maxFile keeps build products and media that nobody ignored out of the
	// snapshots; files larger than this are not covered by undo.
	maxFile = 20 << 20
)

// rawConfig and rawAttributes store every file byte for byte, whatever the
// project converts on checkout, so that undoing restores exactly what was there.
const (
	rawConfig     = "[core]\n\tautocrlf = false\n\tsafecrlf = false\n\tlongpaths = true\n[gc]\n\tauto = 0\n"
	rawAttributes = "* -text -filter -ident -working-tree-encoding -eol\n"
)

// Repo holds the snapshots of one project. Several processes may use it.
type Repo struct {
	project project
	dir     string
	index   string // another index than the one of the working tree, if set
}

// Dir is where the snapshots of every project are.
func Dir(agentDir string) string { return filepath.Join(agentDir, dirName) }

func projectDir(agentDir, root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(Dir(agentDir), hex.EncodeToString(sum[:8]))
}

// Open finds the project that has cwd in it and its snapshots.
func Open(ctx context.Context, agentDir, cwd string, env []string) (r *Repo, err error) {
	p, err := find(ctx, cwd, env)
	if err != nil {
		return nil, err
	}
	dir := projectDir(agentDir, p.root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r = &Repo{project: p, dir: filepath.Join(dir, filesName)}
	unlock, err := r.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	if err := p.create(ctx, r.dir, rawConfig); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(r.dir, "info", "attributes"), []byte(rawAttributes), 0o600); err != nil {
		return nil, err
	}
	return r, nil
}

// Root is the top directory of the project.
func (r *Repo) Root() string { return r.project.root }

func (r *Repo) lock() (func() error, error) { return base.LockFile(r.dir + ".lock") }

func (r *Repo) git(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	env := append(r.project.env[:len(r.project.env):len(r.project.env)], "GIT_DIR="+r.dir, "GIT_WORK_TREE="+r.project.root,
		"GIT_AUTHOR_NAME=endmin", "GIT_AUTHOR_EMAIL=endmin@localhost", "GIT_COMMITTER_NAME=endmin", "GIT_COMMITTER_EMAIL=endmin@localhost")
	if r.index != "" {
		env = append(env, "GIT_INDEX_FILE="+r.index)
	}
	return command{dir: r.project.root, env: env, stdin: stdin}.git(ctx, args...)
}

// Take records the files as they are now and returns the snapshot's id. What
// the project ignores is not in it.
func (r *Repo) Take(ctx context.Context) (tree string, err error) {
	unlock, err := r.lock()
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, unlock)
	return r.take(ctx)
}

func (r *Repo) take(ctx context.Context) (string, error) {
	if err := r.project.follow(filepath.Join("info", "exclude"), filepath.Join(r.dir, "info", "exclude")); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(r.dir, "index")); err != nil {
		// A file that is tracked although it is ignored is found only here.
		tracked, err := command{dir: r.project.root, env: r.project.env}.git(ctx, "ls-files", "-z", "--cached")
		if err != nil {
			return "", err
		}
		if err := r.update(ctx, tracked); err != nil {
			return "", err
		}
	}
	changed, err := r.git(ctx, nil, "ls-files", "-z", "--others", "--modified", "--deleted", "--exclude-standard")
	if err != nil {
		return "", err
	}
	if err := r.update(ctx, changed); err != nil {
		return "", err
	}
	tree, err := r.git(ctx, nil, "write-tree")
	return text(tree), err
}

// update records the files of a NUL separated list as they are, or as gone.
func (r *Repo) update(ctx context.Context, list []byte) error {
	// Kept entries move to the front of list itself.
	kept := list[:0]
	for len(list) > 0 {
		name, rest, _ := bytes.Cut(list, []byte{0})
		list = rest
		if len(name) == 0 || !r.covers(base.View(name)) {
			continue
		}
		kept = append(append(kept, name...), 0)
	}
	if len(kept) == 0 {
		return nil
	}
	_, err := r.git(ctx, kept, "update-index", "--add", "--remove", "--replace", "-z", "--stdin")
	return err
}

// covers says whether a path can be recorded: not a repository within the
// project, nor a file that is too large.
func (r *Repo) covers(name string) bool {
	if strings.HasSuffix(name, "/") {
		return false
	}
	info, err := os.Lstat(filepath.Join(r.project.root, filepath.FromSlash(name)))
	if err != nil {
		return true // gone
	}
	return !info.IsDir() && info.Size() <= maxFile && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0)
}

func text(out []byte) string { return strings.TrimSpace(string(out)) }

// SideEnv is env for git commands in the project that create objects: those go
// to the snapshots, and the index they use is a copy.
func (r *Repo) SideEnv(ctx context.Context, name string) ([]string, error) {
	git := command{dir: r.project.root, env: r.project.env}
	index, err := git.git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return nil, err
	}
	copied := filepath.Join(r.dir, "index-"+name)
	if data, err := os.ReadFile(filepath.FromSlash(text(index))); err == nil {
		if err := os.WriteFile(copied, data, 0o600); err != nil {
			return nil, err
		}
	}
	return append(r.project.env[:len(r.project.env):len(r.project.env)],
		"GIT_INDEX_FILE="+copied,
		"GIT_OBJECT_DIRECTORY="+filepath.Join(r.dir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(r.project.common, "objects")), nil
}
