// Package snapshots keeps a project's files as they were, so that what a model
// changed can be shown and undone. It keeps them in Git repositories of its
// own in the agent directory, also for a project without Git; the project's
// .git is read, and written only to take back commits the user asks to undo.
//
// A Workspace is everything a session works on, made of a Repo for each
// repository or plain directory in it. A Window records what changes while a
// tool runs.
package snapshots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

const (
	dirName   = "snapshots"
	filesName = "files.git"
	headName  = "head.git"
	sinceName = "since"

	// maxScanned keeps build products and media that nobody ignored out of
	// the snapshots. A file a tool names is recorded up to maxNamed.
	maxScanned = 50 << 20
	maxNamed   = 1 << 30
	// A compiled program above maxProgram is left out as well: every build
	// writes another, and the next one brings it back.
	maxProgram = 1 << 20
	// maxIgnored and maxIgnoredFiles bound the ignored files that are
	// recorded as well, such as .env; ignored directories never are.
	maxIgnored      = 1 << 20
	maxIgnoredFiles = 300
	// A directory without Git that holds more than this is not scanned.
	maxPlainFiles = 50_000
	maxPlainBytes = 2 << 30
)

// rawConfig and rawAttributes store every file byte for byte, whatever the
// project converts on checkout, so that undoing restores exactly what was there.
const (
	rawConfig     = "[core]\n\tautocrlf = false\n\tsafecrlf = false\n\tlongpaths = true\n[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n"
	rawAttributes = "* -text -filter -ident -working-tree-encoding -eol\n"
)

// plainExclude is what a directory without Git has no .gitignore for.
const plainExclude = "node_modules/\n.venv/\nvenv/\n__pycache__/\n.cache/\n.tox/\n.gradle/\n.terraform/\n.direnv/\n"

// passing are kinds of ignored files that come and go with every build.
var passing = map[string]bool{
	".log": true, ".pid": true, ".lock": true, ".tmp": true, ".swp": true, ".swo": true, ".sock": true,
	".o": true, ".a": true, ".so": true, ".obj": true, ".d": true, ".pyc": true, ".class": true, ".test": true,
	".out": true, ".prof": true, ".exe": true, ".dll": true, ".tsbuildinfo": true, ".ds_store": true,
}

// Repo holds the snapshots of one repository or plain directory. Several
// processes may use it.
type Repo struct {
	project project
	dir     string
	index   string // another index than the one of the working tree, if set
	// named is set for a directory too large to scan, or too private, such as
	// the home directory: only files that tools name are recorded.
	named bool
}

// Dir is where the snapshots of every project are.
func Dir(agentDir string) string { return filepath.Join(agentDir, dirName) }

func projectDir(agentDir, root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(Dir(agentDir), hex.EncodeToString(sum[:8]))
}

// Open finds the Git repository that has cwd in it and its snapshots.
func Open(ctx context.Context, agentDir, cwd string, env []string) (*Repo, error) {
	p, err := find(ctx, cwd, env)
	if err != nil {
		return nil, err
	}
	return open(ctx, agentDir, p)
}

// openPlain is Open for a directory that is in no repository.
func openPlain(ctx context.Context, agentDir, dir string, env []string) (*Repo, error) {
	r, err := open(ctx, agentDir, project{root: dir, format: "sha1", env: cleanEnv(env)})
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	r.named = r.named || err == nil && holds(dir, home) || tooLarge(ctx, dir)
	return r, nil
}

func open(ctx context.Context, agentDir string, p project) (r *Repo, err error) {
	dir := projectDir(agentDir, p.root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r = &Repo{project: p, dir: filepath.Join(dir, filesName), named: holds(p.root, agentDir)}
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

func holds(dir, inner string) bool {
	return fspath.Within(fspath.ResolveLenient(dir), fspath.ResolveLenient(inner))
}

var errTooLarge = errors.New("snapshots: the directory is too large")

func tooLarge(ctx context.Context, dir string) bool {
	files, size := 0, int64(0)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // what cannot be read is not recorded either
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if strings.Contains("\n"+plainExclude, "\n"+entry.Name()+"/\n") {
				return filepath.SkipDir
			}
			return nil
		}
		if info, err := entry.Info(); err == nil && info.Size() <= maxScanned {
			size += info.Size()
		}
		if files++; files > maxPlainFiles || size > maxPlainBytes {
			return errTooLarge
		}
		return nil
	})
	return err != nil
}

// Root is the top directory of the project.
func (r *Repo) Root() string { return r.project.root }

func (r *Repo) lock() (func() error, error) { return fileio.Lock(r.dir + ".lock") }

func (r *Repo) git(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.gitWithin(ctx, gitTimeout, stdin, args...)
}

func (r *Repo) gitWithin(ctx context.Context, timeout time.Duration, stdin []byte, args ...string) ([]byte, error) {
	env := append(r.project.env[:len(r.project.env):len(r.project.env)], "GIT_DIR="+r.dir, "GIT_WORK_TREE="+r.project.root,
		"GIT_AUTHOR_NAME=endmin", "GIT_AUTHOR_EMAIL=endmin@localhost", "GIT_COMMITTER_NAME=endmin", "GIT_COMMITTER_EMAIL=endmin@localhost")
	if r.index != "" {
		env = append(env, "GIT_INDEX_FILE="+r.index)
	}
	return command{dir: r.project.root, env: env, stdin: stdin, timeout: timeout}.git(ctx, args...)
}

// user runs git in the user's own repository.
func (r *Repo) user(ctx context.Context, env []string, args ...string) ([]byte, error) {
	return command{dir: r.project.root, env: append(r.project.env[:len(r.project.env):len(r.project.env)], env...)}.git(ctx, args...)
}

// state is the files at one moment.
type state struct {
	tree string
	// skipped are the programs and large files that are not recorded, with what tells
	// whether they changed.
	skipped map[string]string
	// nested are the directories within that are repositories of their own.
	nested []string
	// newest is when the latest of the files that changed was written.
	newest time.Time
}

// take records the files as they are now; callers hold the lock.
func (r *Repo) take(ctx context.Context) (state, error) {
	now := state{skipped: map[string]string{}}
	if r.named {
		known, err := r.git(ctx, nil, "ls-files", "-z", "--modified", "--deleted")
		if err != nil {
			return now, err
		}
		if err := r.update(ctx, known, maxNamed, &now); err != nil {
			return now, err
		}
		now.tree, err = r.tree(ctx)
		return now, err
	}
	if err := r.seed(ctx); err != nil {
		return now, err
	}
	changed, err := r.git(ctx, nil, "ls-files", "-z", "--others", "--modified", "--deleted", "--exclude-standard")
	if err != nil {
		return now, err
	}
	ignored, err := r.git(ctx, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return now, err
	}
	if err := r.update(ctx, append(changed, r.notable(ignored)...), maxScanned, &now); err != nil {
		return now, err
	}
	now.tree, err = r.tree(ctx)
	return now, err
}

// seed takes over what the user's repository has beside the files themselves.
func (r *Repo) seed(ctx context.Context) error {
	exclude := filepath.Join(r.dir, "info", "exclude")
	if r.project.common == "" {
		return os.WriteFile(exclude, []byte(plainExclude), 0o600)
	}
	if err := r.project.follow(filepath.Join("info", "exclude"), exclude); err != nil {
		return err
	}
	done := filepath.Join(r.dir, "seeded")
	if _, err := os.Stat(done); err == nil {
		return nil
	}
	// A file that is tracked although it is ignored is found only here.
	tracked, err := r.user(ctx, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return err
	}
	if err := r.update(ctx, tracked, maxScanned, nil); err != nil {
		return err
	}
	return os.WriteFile(done, nil, 0o600)
}

// notable are the ignored files worth recording, in place of list.
func (r *Repo) notable(list []byte) []byte {
	kept, files := list[:0], 0
	for len(list) > 0 {
		name, rest, _ := bytes.Cut(list, []byte{0})
		list = rest
		text := borrow.View(name)
		if text == "" || strings.HasSuffix(text, "/") || passing[strings.ToLower(filepath.Ext(text))] {
			continue
		}
		if info, err := os.Lstat(r.path(text)); err != nil || info.Size() > maxIgnored {
			continue
		}
		kept = append(append(kept, name...), 0)
		if files++; files > maxIgnoredFiles {
			return nil
		}
	}
	return kept
}

func (r *Repo) path(name string) string {
	return filepath.Join(r.project.root, filepath.FromSlash(name))
}

func (r *Repo) tree(ctx context.Context) (string, error) {
	out, err := r.git(ctx, nil, "write-tree")
	return text(out), err
}

// update records the files of a NUL separated list as they are, or as gone,
// and notes in now, if given, what it leaves out.
func (r *Repo) update(ctx context.Context, list []byte, limit int64, now *state) error {
	// Kept entries move to the front of list itself.
	kept := list[:0]
	for len(list) > 0 {
		name, rest, _ := bytes.Cut(list, []byte{0})
		list = rest
		if len(name) == 0 {
			continue
		}
		info, err := os.Lstat(r.path(borrow.View(name)))
		switch {
		case err != nil: // gone
			if now != nil {
				now.newest = latest(now.newest, time.Now())
			}
		case info.IsDir():
			if now != nil {
				now.nested = append(now.nested, strings.TrimSuffix(string(name), "/"))
			}
			continue
		case !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0:
			continue
		case info.Size() > limit, now != nil && limit == maxScanned && info.Size() > maxProgram && fileio.IsProgram(r.path(borrow.View(name))):
			if now != nil {
				now.skipped[string(name)] = fmt.Sprint(info.Size(), info.ModTime().UnixNano())
			}
			continue
		}
		if err == nil && now != nil {
			now.newest = latest(now.newest, info.ModTime())
		}
		kept = append(append(kept, name...), 0)
	}
	if len(kept) == 0 {
		return nil
	}
	_, err := r.git(ctx, kept, "update-index", "--add", "--remove", "--replace", "-z", "--stdin")
	return err
}

// touch records one file, whether or not it is ignored.
func (r *Repo) touch(ctx context.Context, name string) (state, error) {
	var now state
	changed, err := r.git(ctx, nil, "ls-files", "-z", "--others", "--modified", "--deleted", "--", ":(literal)"+name)
	if err != nil {
		return now, err
	}
	if len(changed) > 0 {
		now.skipped = map[string]string{}
		if err := r.update(ctx, append([]byte(name), 0), maxNamed, &now); err != nil {
			return now, err
		}
	}
	now.tree, err = r.tree(ctx)
	return now, err
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// others notes that files changed while no tool ran, and when: the history of
// a project that becomes a repository has a place for that. Callers hold the
// lock.
func (r *Repo) others(now state) error {
	if now.newest.IsZero() {
		return nil
	}
	at := latest(r.since(), now.newest)
	if present := time.Now(); at.After(present) {
		at = present
	}
	return os.WriteFile(filepath.Join(r.dir, sinceName), []byte(at.Format(time.RFC3339Nano)), 0o600)
}

func (r *Repo) since() time.Time {
	data, err := os.ReadFile(filepath.Join(r.dir, sinceName))
	if err != nil {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, string(data))
	if err != nil {
		return time.Time{}
	}
	return at
}

func text(out []byte) string { return strings.TrimSpace(string(out)) }

func (r *Repo) side(index string) []string {
	return []string{
		"GIT_INDEX_FILE=" + index,
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(r.dir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(r.project.common, "objects"),
	}
}

// copyIndex copies the user's index, for use beside it.
func (r *Repo) copyIndex(name string) (string, error) {
	copied := filepath.Join(r.dir, "index-"+name)
	data, err := os.ReadFile(filepath.Join(r.project.gitDir, "index"))
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Remove(copied); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return copied, nil
	}
	if err != nil {
		return "", err
	}
	return copied, os.WriteFile(copied, data, 0o600)
}
