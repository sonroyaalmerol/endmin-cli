package snapshots

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

// ErrNoHead says the project has no commit yet.
var ErrNoHead = errors.New("snapshots: the repository has no commit")

// WithHead checks the project's HEAD commit out into a directory of its own
// for the time of fn. The directory is a worktree of a repository in the agent
// directory, so the project's .git does not learn of it.
func WithHead(ctx context.Context, agentDir, cwd string, env []string, fn func(dir string) error) (err error) {
	p, err := find(ctx, cwd, env)
	if err != nil {
		return err
	}
	head, err := command{dir: p.root, env: p.env}.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNoHead, p.root)
	}
	dir := projectDir(agentDir, p.root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	repo := filepath.Join(dir, headName)
	unlock, err := fileio.Lock(repo + ".lock")
	if err != nil {
		return err
	}
	// The project's settings decide how files are checked out.
	config := fmt.Sprintf("[include]\n\tpath = %q\n[core]\n\tbare = true\n\tlongpaths = true\n[lfs]\n\tstorage = %q\n[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n",
		filepath.ToSlash(filepath.Join(p.common, "config")), filepath.ToSlash(filepath.Join(p.common, "lfs")))
	err = p.create(ctx, repo, config)
	if err == nil {
		err = p.follow(filepath.Join("info", "attributes"), filepath.Join(repo, "info", "attributes"))
	}
	if err == nil {
		err = p.follow("shallow", filepath.Join(repo, "shallow"))
	}
	if err := errors.Join(err, unlock()); err != nil {
		return err
	}
	// What a crash leaves behind is swept when the next one is made.
	scratch, err := scratch.New(filepath.Join(dir, "head"))
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, scratch.Close)
	tree := filepath.Join(scratch.Path(), filepath.Base(p.root))
	git := command{dir: repo, env: append(p.env[:len(p.env):len(p.env)], "GIT_DIR="+repo)}
	if _, err := git.git(ctx, "worktree", "prune"); err != nil {
		return err
	}
	if _, err := git.git(ctx, "worktree", "add", "--quiet", "--detach", tree, text(head)); err != nil {
		return err
	}
	defer base.JoinErr(&err, func() error {
		_, err := git.git(context.WithoutCancel(ctx), "worktree", "remove", "--force", "--force", tree)
		return err
	})
	// Run the same relative project in a monorepo. A module directory
	// may be missing or a symlink in HEAD even when it exists locally.
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return err
	}
	rel, ok := fspath.Rel(resolvedPath(p.root), resolvedPath(abs))
	if !ok {
		return fmt.Errorf("snapshots: %q is outside the repository", cwd)
	}
	if rel == "" {
		return fn(tree)
	}
	root, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return err
	}
	dirInHead, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	if !fspath.Within(root, dirInHead) {
		return fmt.Errorf("snapshots: %q resolves outside the checkout", rel)
	}
	return fn(dirInHead)
}

// resolvedPath also expands Windows short names such as RUNNER~1, which git
// never reports in a repository root.
func resolvedPath(path string) string {
	if full, err := filepath.EvalSymlinks(path); err == nil {
		return full
	}
	return fspath.ResolveLenient(path)
}
