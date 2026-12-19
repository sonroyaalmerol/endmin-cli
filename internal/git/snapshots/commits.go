package snapshots

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// headMove is how a tool call moved the branch that is checked out, as a
// commit does.
type headMove struct {
	Branch string `json:"branch"`
	From   string `json:"from"` // empty before the first commit
	To     string `json:"to"`
	// Index is the staged files before, as a tree in the snapshots.
	Index string `json:"index,omitempty"`
	// Other is set when it did something else, such as switch branches.
	Other bool `json:"other,omitempty"`
}

// head is where the user's repository is.
type head struct {
	commit string
	ref    string // the HEAD file
	index  string // the user's index, copied beside the snapshots for write-tree
}

func (r *Repo) head(ctx context.Context) (head, error) {
	if r.project.common == "" {
		return head{}, nil
	}
	ref, err := os.ReadFile(filepath.Join(r.project.gitDir, "HEAD"))
	if err != nil {
		return head{}, err
	}
	index, err := r.copyIndex("user")
	if err != nil {
		return head{}, err
	}
	return head{commit: r.commit(ctx), ref: string(ref), index: index}, nil
}

// commit is HEAD's, or empty when there is none.
func (r *Repo) commit(ctx context.Context) string {
	out, err := r.user(ctx, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return text(out)
}

func (r *Repo) branch(ctx context.Context) string {
	out, err := r.user(ctx, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return text(out)
}

// moved is what happened to HEAD since before; nil when nothing did.
func (r *Repo) moved(ctx context.Context, before head) (*headMove, error) {
	if r.project.common == "" {
		return nil, nil
	}
	ref, err := os.ReadFile(filepath.Join(r.project.gitDir, "HEAD"))
	if err != nil {
		return nil, err
	}
	now := r.commit(ctx)
	if now == before.commit && string(ref) == before.ref {
		return nil, nil
	}
	move := &headMove{Branch: r.branch(ctx), From: before.commit, To: now}
	move.Other = string(ref) != before.ref || move.Branch == "" || now == "" || before.commit != "" && !r.ancestor(ctx, before.commit, now)
	if move.Other {
		return move, nil
	}
	tree, err := r.user(ctx, r.side(before.index), "write-tree")
	if err == nil { // it fails in the middle of a merge
		move.Index = text(tree)
	}
	return move, nil
}

func (r *Repo) ancestor(ctx context.Context, old, recent string) bool {
	_, err := r.user(ctx, nil, "merge-base", "--is-ancestor", old, recent)
	return err == nil
}

// then is the move that a and the later b make together.
func (a *headMove) then(b *headMove) *headMove {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return &headMove{Branch: a.Branch, From: a.From, To: b.To, Index: a.Index, Other: a.Other || b.Other || a.Branch != b.Branch || a.To != b.From}
}

// commits are the subjects of what move added, or why it cannot be reversed.
func (r *Repo) commits(ctx context.Context, move *headMove, redo bool) (subjects []string, why string) {
	at := move.To
	if redo {
		at = move.From
	}
	switch {
	case move.Other:
		return nil, "the model also switched branches or rewrote history, which stays as it is"
	case r.branch(ctx) != move.Branch || r.commit(ctx) != at:
		return nil, "the branch moved on since the model's commits, so they stay"
	}
	pushed, err := r.user(ctx, nil, "for-each-ref", "--count=1", "--format=%(refname:short)", "--contains="+move.To, "refs/remotes")
	if !redo && (err != nil || text(pushed) != "") {
		return nil, "the model's commits are pushed already, so they stay; git revert takes them back"
	}
	span := move.To
	if move.From != "" {
		span = move.From + ".." + move.To
	}
	out, err := r.user(ctx, nil, "log", "--format=%h %s", span)
	if err != nil {
		return nil, "the model's commits cannot be read, so they stay"
	}
	return strings.Split(text(out), "\n"), ""
}

// moveBack takes the commits of move off the branch, or puts them on again.
// The files are not touched; the commits stay in the reflog.
func (r *Repo) moveBack(ctx context.Context, move *headMove, redo bool) error {
	from, to, index, reason := move.To, move.From, move.Index, "endmin: /undo"
	if redo {
		from, to, index, reason = to, from, "", "endmin: /redo"
	}
	none := strings.Repeat("0", max(len(from), len(to)))
	args := []string{"update-ref", "-m", reason, move.Branch, to, from}
	switch {
	case to == "":
		args = []string{"update-ref", "-m", reason, "-d", move.Branch, from}
	case from == "":
		args[5] = none
	}
	if _, err := r.user(ctx, nil, args...); err != nil {
		return fmt.Errorf("take back the commits: %w", err)
	}
	if index == "" {
		index = to
	}
	if err := r.stage(ctx, index); err != nil {
		return fmt.Errorf("restore the staged files: %w", err)
	}
	if _, err := r.user(ctx, nil, "update-index", "-q", "--refresh"); err != nil && ctx.Err() != nil {
		return ctx.Err() // it also fails when files differ, as they may
	}
	return nil
}

// stage makes the files of tree, which may be in the snapshots, the staged
// ones of the user's repository; with no tree, none are.
func (r *Repo) stage(ctx context.Context, tree string) (err error) {
	made := filepath.Join(r.dir, "index-staged")
	if err := os.Remove(made); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	env := r.side(made)
	if _, err := r.user(ctx, env, "read-tree", "--empty"); err != nil {
		return err
	}
	if tree != "" {
		files, err := r.user(ctx, env, "ls-tree", "-r", "-z", "--full-tree", tree)
		if err != nil {
			return err
		}
		// From a list, as read-tree would note the tree in the index, and the
		// user's repository does not have it.
		add := command{dir: r.project.root, env: append(r.project.env[:len(r.project.env):len(r.project.env)], env...), stdin: files}
		if _, err := add.git(ctx, "update-index", "-z", "--index-info"); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(made)
	if err != nil {
		return err
	}
	// As git itself replaces the index.
	lock := filepath.Join(r.project.gitDir, "index.lock")
	file, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(lock))
	}
	return fileio.Replace(lock, filepath.Join(r.project.gitDir, "index"))
}
