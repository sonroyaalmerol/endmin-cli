package snapshots

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

var (
	// ErrRepository says the project is a Git repository already.
	ErrRepository = errors.New("snapshots: the project is in a Git repository already")
	// ErrNotScanned says only single files of the directory are recorded.
	ErrNotScanned = errors.New("snapshots: the directory is too large, or holds the home directory, so its files are not all recorded")
	// ErrNoIdentity says Git does not know whose commits it would make.
	ErrNoIdentity = errors.New("snapshots: Git does not know your name and email")
)

const (
	adoptRef     = "refs/adopt/history"
	adoptInitial = "Initial files"
	adoptByHand  = "Change files by hand"
	adoptUnnamed = "Change files"
	adoptIgnore  = "Ignore what does not belong in the repository"
	adoptSubject = 72
	// maxInspected is the largest file Inspect shows.
	maxInspected = 1 << 20
)

// Commit is one step of the history a directory gets as a repository.
type Commit struct {
	At      time.Time
	Subject string
	// Files is how many files it changes.
	Files int

	tree string
}

// History is what is recorded of a directory without Git.
type History struct {
	Root    string
	Commits []Commit
	repo    *Repo
}

// History reads what is recorded of the session's directory, oldest first. The
// last commit is the files as they are now.
func (w *Workspace) History(ctx context.Context) (history *History, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	index := slices.IndexFunc(w.repos, func(r *Repo) bool { return fspath.Within(r.project.root, w.top) })
	if index < 0 {
		return nil, ErrNotScanned
	}
	repo := w.repos[index]
	if repo.project.common != "" {
		return nil, ErrRepository
	}
	if repo.named {
		return nil, ErrNotScanned
	}
	unlock, err := repo.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	commits, err := repo.history(ctx)
	if err != nil {
		return nil, err
	}
	return &History{Root: repo.project.root, Commits: commits, repo: repo}, nil
}

func (r *Repo) history(ctx context.Context) ([]Commit, error) {
	edits, err := r.list(ctx, editsRef)
	if err != nil {
		return nil, err
	}
	now, err := r.take(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.others(now); err != nil {
		return nil, err
	}
	var commits []Commit
	last := ""
	add := func(tree, subject string, at time.Time) error {
		out, err := r.git(ctx, nil, "rev-parse", "--verify", tree)
		if err != nil {
			return err
		}
		if tree = text(out); tree == last {
			return nil
		}
		if len(commits) > 0 {
			// A file keeps its time when it is copied here from elsewhere.
			at = latest(at, commits[len(commits)-1].At)
		}
		last = tree
		commits = append(commits, Commit{At: at, Subject: subject, tree: tree})
		return nil
	}
	others := func() string {
		if len(commits) == 0 {
			return adoptInitial
		}
		return adoptByHand
	}
	for _, edit := range edits {
		since := edit.Since
		if since.IsZero() || since.After(edit.At) {
			since = edit.At
		}
		if err := add(edit.before, others(), since); err != nil {
			return nil, err
		}
		if err := add(edit.after, subject(edit.Text), edit.At); err != nil {
			return nil, err
		}
	}
	at := r.since()
	if at.IsZero() {
		at = time.Now()
	}
	if err := add(now.tree, others(), at); err != nil {
		return nil, err
	}
	return r.counted(ctx, commits)
}

// subject is the first line of a commit message made of what the user asked.
func subject(request string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(request), "\n")
	if line == "" || strings.HasPrefix(line, "/") {
		return adoptUnnamed
	}
	return base.Clip(line, adoptSubject)
}

// counted drops the commits that change nothing and counts files of the rest.
func (r *Repo) counted(ctx context.Context, commits []Commit) ([]Commit, error) {
	empty, err := r.git(ctx, []byte{}, "mktree")
	if err != nil {
		return nil, err
	}
	before := text(empty)
	kept := commits[:0]
	for _, commit := range commits {
		out, err := r.git(ctx, nil, "diff-tree", "-r", "-z", "--name-only", "--no-renames", before, commit.tree)
		if err != nil {
			return nil, err
		}
		if commit.Files = bytes.Count(out, []byte{0}); commit.Files > 0 {
			kept = append(kept, commit)
			before = commit.tree
		}
	}
	return kept, nil
}

// Inspect shows look every version of every file in the history, for secrets
// that must not get into a repository. Large files are left out.
func (h *History) Inspect(ctx context.Context, look func(path string, data []byte)) error {
	paths := map[string][]string{} // by object
	for _, commit := range h.Commits {
		out, err := h.repo.git(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", commit.tree)
		if err != nil {
			return err
		}
		for record := range strings.SplitSeq(string(out), "\x00") {
			header, path, ok := strings.Cut(record, "\t")
			if fields := strings.Fields(header); ok && len(fields) == 3 && !slices.Contains(paths[fields[2]], path) {
				paths[fields[2]] = append(paths[fields[2]], path)
			}
		}
	}
	var ids base.TextBuffer
	for id := range paths {
		ids.Add(id + "\n")
	}
	sizes, err := h.repo.git(ctx, []byte(ids.String()), "cat-file", "--batch-check=%(objectname) %(objectsize)")
	if err != nil {
		return err
	}
	var small base.TextBuffer
	for line := range strings.SplitSeq(text(sizes), "\n") {
		id, size, _ := strings.Cut(line, " ")
		if n, err := strconv.Atoi(size); err == nil && n <= maxInspected {
			small.Add(id + "\n")
		}
	}
	out, err := h.repo.git(ctx, []byte(small.String()), "cat-file", "--batch=%(objectname) %(objectsize)")
	if err != nil {
		return err
	}
	for reader := bufio.NewReader(bytes.NewReader(out)); ; {
		header, err := reader.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		id, size, _ := strings.Cut(strings.TrimSpace(header), " ")
		n, err := strconv.Atoi(size)
		if err != nil {
			return fmt.Errorf("snapshots: unexpected object header %q", header)
		}
		data := make([]byte, n+1) // and the line break after it
		if _, err := io.ReadFull(reader, data); err != nil {
			return err
		}
		for _, path := range paths[id] {
			look(path, data[:n])
		}
	}
}

// Adopt makes the directory of history a Git repository with those commits,
// each with its own time and the user as author, and without the files named
// in leaveOut, which are ignored from then on. It returns the commits made. If
// anything fails, the directory is as it was.
func (w *Workspace) Adopt(ctx context.Context, history *History, leaveOut []string) (made []Commit, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	repo := history.repo
	root := repo.project.root
	dotGit := filepath.Join(root, ".git")
	if _, err := os.Lstat(dotGit); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(ErrRepository, err)
	}
	author, err := repo.identity(ctx)
	if err != nil {
		return nil, err
	}
	unlock, err := repo.lock()
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, unlock)
	commits, err := repo.history(ctx)
	if err != nil {
		return nil, err
	}
	restore, err := repo.ignore(leaveOut)
	if err != nil {
		return nil, err
	}
	finished := false
	defer func() {
		if !finished {
			err = errors.Join(err, restore(), os.RemoveAll(dotGit))
		}
	}()
	now, err := repo.take(ctx)
	if err != nil {
		return nil, err
	}
	commits = append(commits, Commit{At: time.Now(), Subject: adoptIgnore, tree: now.tree})
	if made, err = repo.commitAll(ctx, commits, leaveOut, author); err != nil {
		return nil, err
	}
	if _, err := repo.user(ctx, nil, "init", "--quiet", "--object-format=sha1", "."); err != nil {
		return nil, err
	}
	branch := repo.branch(ctx)
	for _, args := range [][]string{
		{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--update-head-ok", repo.dir, "+" + adoptRef + ":" + branch},
		{"reset", "--quiet"},
	} {
		if _, err := repo.user(ctx, nil, args...); err != nil {
			return nil, err
		}
	}
	if _, err := repo.git(ctx, nil, "update-ref", "-d", adoptRef); err != nil {
		return nil, err
	}
	project, err := find(ctx, root, repo.project.env)
	if err != nil {
		return nil, err
	}
	finished = true
	repo.project = project
	return made, nil
}

// identity is the user's, as Git has it for commits here.
func (r *Repo) identity(ctx context.Context) ([]string, error) {
	out, err := r.user(ctx, nil, "-c", "user.useConfigOnly=true", "var", "GIT_AUTHOR_IDENT")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoIdentity, err)
	}
	name, rest, ok := strings.Cut(text(out), " <")
	email, _, closed := strings.Cut(rest, ">")
	if !ok || !closed || name == "" {
		return nil, ErrNoIdentity
	}
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}, nil
}

// ignore adds names, and the directories that were never recorded, to the
// project's .gitignore. restore puts it back.
func (r *Repo) ignore(names []string) (restore func() error, err error) {
	path := filepath.Join(r.project.root, ".gitignore")
	old, err := os.ReadFile(path)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return nil, err
	}
	known := strings.Split(strings.ReplaceAll(string(old), "\r\n", "\n"), "\n")
	var lines []string
	add := func(line string) {
		if !slices.Contains(known, line) && !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	for _, dir := range strings.Fields(plainExclude) {
		if _, err := os.Stat(filepath.Join(r.project.root, strings.TrimSuffix(dir, "/"))); err == nil {
			add(dir)
		}
	}
	for _, name := range names {
		add("/" + ignoreEscape.Replace(name))
	}
	if len(lines) == 0 {
		return func() error { return nil }, nil
	}
	content := string(old)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := os.WriteFile(path, []byte(content+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return nil, err
	}
	return func() error {
		if missing {
			return os.Remove(path)
		}
		return os.WriteFile(path, old, 0o644)
	}, nil
}

var ignoreEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// commitAll makes the commits in the snapshots, without leaveOut, under
// adoptRef.
func (r *Repo) commitAll(ctx context.Context, commits []Commit, leaveOut []string, author []string) ([]Commit, error) {
	scratch := *r
	scratch.index = filepath.Join(r.dir, "index-adopt")
	gone := []byte(strings.Join(leaveOut, "\x00") + "\x00")
	for i := range commits {
		if len(leaveOut) == 0 {
			break
		}
		if _, err := scratch.git(ctx, nil, "read-tree", commits[i].tree); err != nil {
			return nil, err
		}
		if _, err := scratch.git(ctx, bytes.Clone(gone), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return nil, err
		}
		tree, err := scratch.tree(ctx)
		if err != nil {
			return nil, err
		}
		commits[i].tree = tree
	}
	commits, err := r.counted(ctx, commits)
	if err != nil {
		return nil, err
	}
	parent := ""
	env := append(slices.Clone(r.project.env), "GIT_DIR="+r.dir)
	env = append(env, author...)
	for _, commit := range commits {
		args := []string{"commit-tree", commit.tree, "-F", "-"}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		date := commit.At.Format(time.RFC3339)
		out, err := command{dir: r.dir, env: append(env[:len(env):len(env)], "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date), stdin: []byte(commit.Subject + "\n")}.git(ctx, args...)
		if err != nil {
			return nil, err
		}
		parent = text(out)
	}
	if parent == "" {
		return nil, ErrNothing
	}
	_, err = r.git(ctx, nil, "update-ref", adoptRef, parent)
	return commits, err
}
