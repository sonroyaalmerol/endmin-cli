package snapshots

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

// maxRepos bounds the repositories within others that are looked into.
const maxRepos = 64

// Workspace is what a session works on: its directory and those added to it,
// each with the repositories inside. It is safe for use by several goroutines.
type Workspace struct {
	agentDir string
	env      []string

	mu    sync.Mutex
	top   string
	repos []*Repo
	found map[string]bool // directories that were looked at
}

// OpenWorkspace opens dirs, of which the first is the session's own.
func OpenWorkspace(ctx context.Context, agentDir string, dirs []string, env []string) (*Workspace, error) {
	w := &Workspace{agentDir: agentDir, env: env, found: map[string]bool{}}
	for _, dir := range dirs {
		dir = fspath.ResolveLenient(dir)
		if fspath.Within(fspath.ResolveLenient(agentDir), dir) {
			continue
		}
		if w.top == "" {
			w.top = dir
		}
		repo, err := Open(ctx, agentDir, dir, env)
		if errors.Is(err, ErrNoRepository) && !w.has(dir) {
			repo, err = openPlain(ctx, agentDir, dir, env)
		}
		if err != nil {
			if errors.Is(err, ErrNoRepository) {
				continue
			}
			return nil, err
		}
		w.add(repo)
	}
	return w, nil
}

// has says whether dir is in a directory that is open already.
func (w *Workspace) has(dir string) bool {
	return slices.ContainsFunc(w.repos, func(r *Repo) bool { return fspath.Within(r.project.root, dir) })
}

func (w *Workspace) add(repo *Repo) {
	if !w.found[repo.project.root] {
		w.found[repo.project.root] = true
		w.repos = append(w.repos, repo)
	}
}

// enter opens the repository at dir, inside one that is open.
func (w *Workspace) enter(ctx context.Context, dir string) (*Repo, error) {
	if w.found[dir] || len(w.repos) >= maxRepos {
		return nil, nil
	}
	repo, err := Open(ctx, w.agentDir, dir, w.env)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || !fspath.Within(dir, repo.project.root) {
		w.found[dir] = true // not a repository after all
		return nil, nil
	}
	w.add(repo)
	return repo, nil
}

// Window records what changes while a tool runs.
type Window struct {
	workspace *Workspace
	parts     []windowPart
}

type windowPart struct {
	repo   *Repo
	before state
	head   head
	names  []string
}

// Begin opens a window on every file.
func (w *Workspace) Begin(ctx context.Context) (*Window, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	window := &Window{workspace: w}
	var errs []error
	// Taking a repository may find more inside.
	for i := 0; i < len(w.repos); i++ {
		part, err := w.repos[i].begin(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, nested := range part.before.nested {
			if _, err := w.enter(ctx, part.repo.path(nested)); err != nil {
				errs = append(errs, err)
			}
		}
		window.parts = append(window.parts, part)
	}
	return window, errors.Join(errs...)
}

func (r *Repo) begin(ctx context.Context) (part windowPart, err error) {
	unlock, err := r.lock()
	if err != nil {
		return part, err
	}
	defer base.JoinErr(&err, unlock)
	part.repo = r
	if part.before, err = r.take(ctx); err != nil {
		return part, err
	}
	if err := r.others(part.before); err != nil {
		return part, err
	}
	part.head, err = r.head(ctx)
	return part, err
}

func (w *Workspace) BeginFiles(ctx context.Context, paths ...string) (*Window, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	window := &Window{workspace: w}
	for _, path := range paths {
		repo, name, err := w.locate(ctx, path)
		if err != nil {
			return nil, err
		}
		if repo == nil {
			continue
		}
		at := slices.IndexFunc(window.parts, func(part windowPart) bool { return part.repo == repo })
		if at < 0 {
			at = len(window.parts)
			window.parts = append(window.parts, windowPart{repo: repo})
		}
		window.parts[at].names = append(window.parts[at].names, name)
	}
	if len(window.parts) == 0 {
		return nil, nil
	}
	for i := range window.parts {
		if err := window.parts[i].beginFiles(ctx); err != nil {
			return nil, err
		}
	}
	return window, nil
}

func (p *windowPart) beginFiles(ctx context.Context) (err error) {
	unlock, err := p.repo.lock()
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	if p.before, err = p.repo.touchAll(ctx, p.names); err != nil {
		return err
	}
	return p.repo.others(p.before)
}

func (w *Workspace) locate(ctx context.Context, path string) (*Repo, string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.top, path)
	}
	// The file itself may be a link, which is what is recorded.
	path = filepath.Join(fspath.ResolveLenient(filepath.Dir(path)), filepath.Base(path))
	if !w.has(path) {
		return nil, "", nil
	}
	for dir := filepath.Dir(path); w.has(dir) && !w.found[dir]; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			if _, err := w.enter(ctx, dir); err != nil {
				return nil, "", err
			}
			break
		}
	}
	var repo *Repo
	for _, r := range w.repos {
		if fspath.Within(r.project.root, path) && (repo == nil || len(r.project.root) > len(repo.project.root)) {
			repo = r
		}
	}
	name, err := filepath.Rel(repo.project.root, path)
	if err != nil || name == ".git" || strings.HasPrefix(name, ".git"+string(filepath.Separator)) {
		return nil, "", err
	}
	return repo, filepath.ToSlash(name), nil
}

// End closes the window and records what changed as edit, if anything did.
func (window *Window) End(ctx context.Context, edit Edit) error {
	if window == nil {
		return nil
	}
	window.workspace.mu.Lock()
	defer window.workspace.mu.Unlock()
	var errs []error
	for _, part := range window.parts {
		errs = append(errs, part.end(ctx, edit))
	}
	return errors.Join(errs...)
}

func (p windowPart) end(ctx context.Context, edit Edit) (err error) {
	unlock, err := p.repo.lock()
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	if len(p.names) > 0 {
		after, err := p.repo.touchAll(ctx, p.names)
		if err != nil {
			return err
		}
		return p.repo.record(ctx, p.before.tree, after.tree, edit)
	}
	after, err := p.repo.take(ctx)
	if err != nil {
		return err
	}
	for file, was := range p.before.skipped {
		if after.skipped[file] != was {
			edit.Uncovered = append(edit.Uncovered, file)
		}
	}
	for file := range after.skipped {
		if _, known := p.before.skipped[file]; !known {
			edit.Uncovered = append(edit.Uncovered, file)
		}
	}
	slices.Sort(edit.Uncovered)
	if edit.Head, err = p.repo.moved(ctx, p.head); err != nil {
		return err
	}
	return p.repo.record(ctx, p.before.tree, after.tree, edit)
}

// PutBack puts the files that changed since the window opened back as they
// were, except those keep keeps; keep is given every changed file, by its
// full path. It returns the files it put back.
func (window *Window) PutBack(ctx context.Context, keep func(path string) bool) ([]string, error) {
	if window == nil {
		return nil, nil
	}
	window.workspace.mu.Lock()
	defer window.workspace.mu.Unlock()
	var put []string
	var errs []error
	for _, p := range window.parts {
		back, err := p.putBack(ctx, keep)
		put = append(put, back...)
		errs = append(errs, err)
	}
	return put, errors.Join(errs...)
}

// Changed are the files that changed since the window opened, by their full
// paths.
func (window *Window) Changed(ctx context.Context) ([]string, error) {
	if window == nil {
		return nil, nil
	}
	window.workspace.mu.Lock()
	defer window.workspace.mu.Unlock()
	var changed []string
	var errs []error
	for _, p := range window.parts {
		files, err := p.changed(ctx)
		changed = append(changed, files...)
		errs = append(errs, err)
	}
	return changed, errors.Join(errs...)
}

func (p windowPart) changed(ctx context.Context) (files []string, err error) {
	unlock, err := p.repo.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	after, err := p.repo.take(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := p.repo.diff(ctx, p.before.tree, after.tree)
	for _, e := range entries {
		files = append(files, p.repo.path(e.path))
	}
	return files, err
}

func (p windowPart) putBack(ctx context.Context, keep func(path string) bool) (put []string, err error) {
	unlock, err := p.repo.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	after, err := p.repo.take(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := p.repo.diff(ctx, p.before.tree, after.tree)
	if err != nil {
		return nil, err
	}
	var index base.TextBuffer
	for _, e := range entries {
		if path := p.repo.path(e.path); !keep(path) {
			index.Addf("%s %s\t%s\x00", e.from.mode, e.from.id, e.path)
			put = append(put, path)
		}
	}
	if len(put) == 0 {
		return nil, nil
	}
	end, err := p.repo.combine(ctx, after.tree, index.String())
	if err != nil {
		return nil, err
	}
	return put, (&part{repo: p.repo, now: after.tree, end: end}).write(ctx, false)
}

// Plan is what undoing, or redoing, the edits for one request would do.
type Plan struct {
	Edit Edit
	// Changes are the files it puts back, Kept those it leaves alone because
	// they changed since, and Uncovered those not recorded.
	Changes   []Change
	Kept      []string
	Uncovered []string
	// Commits are those it can take back as well, or put back, and Notes say
	// what stays of what was done to the repositories.
	Commits []string
	Notes   []string

	parts []*part
}

// Undo plans to take back the changes for the latest request that made some.
// Nothing happens until Apply.
func (w *Workspace) Undo(ctx context.Context) (Plan, error) { return w.plan(ctx, false) }

// Redo plans to bring back what was undone last.
func (w *Workspace) Redo(ctx context.Context) (Plan, error) { return w.plan(ctx, true) }

// latest are the edits for the request of the latest edit under prefix, by
// repository, each oldest first.
func (w *Workspace) latest(ctx context.Context, prefix string) (last Edit, edits map[*Repo][]Edit, err error) {
	all := map[*Repo][]Edit{}
	var errs []error
	for _, repo := range w.repos {
		list, err := repo.list(ctx, prefix)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		all[repo] = list
		for _, edit := range list {
			// The latest is undone first, the one undone last redone first.
			if last.ref == "" || edit.At.After(last.At) == (prefix == editsRef) {
				last = edit
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Edit{}, nil, err
	}
	if last.ref == "" {
		return Edit{}, nil, ErrNothing
	}
	for repo, list := range all {
		list = slices.DeleteFunc(list, func(e Edit) bool { return e.Request != last.Request })
		if len(list) == 0 {
			delete(all, repo)
			continue
		}
		all[repo] = list
	}
	return last, all, nil
}

func (w *Workspace) plan(ctx context.Context, redo bool) (Plan, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	prefix := editsRef
	if redo {
		prefix = undoneRef
	}
	last, edits, err := w.latest(ctx, prefix)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Edit: last}
	for _, repo := range w.repos {
		list, ok := edits[repo]
		if !ok {
			continue
		}
		if !redo {
			slices.Reverse(list)
		}
		part, err := repo.planLocked(ctx, list, redo)
		if err != nil {
			return Plan{}, err
		}
		plan.parts = append(plan.parts, part)
		for _, change := range part.changes {
			change.Path = w.show(repo, change.Path)
			plan.Changes = append(plan.Changes, change)
		}
		for _, name := range part.kept {
			plan.Kept = append(plan.Kept, w.show(repo, name))
		}
		for _, edit := range list {
			for _, name := range edit.Uncovered {
				plan.Uncovered = append(plan.Uncovered, w.show(repo, name))
			}
		}
		plan.Commits = append(plan.Commits, part.commits...)
		if part.why != "" {
			plan.Notes = append(plan.Notes, part.why)
		}
	}
	slices.Sort(plan.Uncovered)
	plan.Uncovered = slices.Compact(plan.Uncovered)
	return plan, nil
}

func (r *Repo) planLocked(ctx context.Context, edits []Edit, redo bool) (p *part, err error) {
	unlock, err := r.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	return r.plan(ctx, edits, redo)
}

// show is a file of repo as the user knows it.
func (w *Workspace) show(repo *Repo, name string) string {
	path := repo.path(name)
	if rel, err := filepath.Rel(w.top, path); err == nil && fspath.Within(w.top, path) {
		return filepath.ToSlash(rel)
	}
	return path
}

// Apply carries out a plan, with its commits if those are wanted. It checks
// every file first and does nothing when one changed since the plan was made.
func (w *Workspace) Apply(ctx context.Context, plan Plan, commits bool) (err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, part := range plan.parts {
		unlock, err := part.repo.lock()
		if err != nil {
			return err
		}
		defer base.JoinErr(&err, unlock)
	}
	for _, check := range []bool{true, false} {
		for _, part := range plan.parts {
			if err := part.write(ctx, check); err != nil {
				return err
			}
		}
	}
	var errs []error
	for _, part := range plan.parts {
		if commits && len(part.commits) > 0 {
			errs = append(errs, part.repo.moveBack(ctx, part.move, part.redo))
		}
		errs = append(errs, part.done(ctx))
	}
	return errors.Join(errs...)
}

// Diff is the text of what was changed for the latest request, as git diff
// shows it.
func (w *Workspace) Diff(ctx context.Context) (Edit, string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	last, edits, err := w.latest(ctx, editsRef)
	if err != nil {
		return Edit{}, "", err
	}
	type piece struct {
		at   time.Time
		text string
	}
	var pieces []piece
	for repo, list := range edits {
		prefix := w.show(repo, "")
		if prefix != "" && prefix != "." {
			prefix = strings.TrimSuffix(prefix, "/") + "/"
		} else {
			prefix = ""
		}
		// Edits that follow on each other are one already; between others
		// the user changed something.
		for _, edit := range list {
			out, err := repo.git(ctx, nil, "diff-tree", "-r", "-p", "--no-ext-diff", "--no-textconv", "--no-color", "--find-renames",
				"--src-prefix=a/"+prefix, "--dst-prefix=b/"+prefix, edit.before, edit.after)
			if err != nil {
				return Edit{}, "", err
			}
			pieces = append(pieces, piece{edit.At, string(out)})
		}
	}
	slices.SortStableFunc(pieces, func(a, b piece) int { return cmp.Compare(a.at.UnixNano(), b.at.UnixNano()) })
	var diff base.TextBuffer
	for _, p := range pieces {
		diff.Add(p.text)
	}
	return last, diff.String(), nil
}
