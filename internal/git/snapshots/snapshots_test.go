package snapshots_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	gitrepo "github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type fixture struct {
	t     testing.TB
	agent string
	root  string
	dirs  []string // added to the session
	work  *snapshots.Workspace
	turns int
}

func git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=u", "-c", "user.email=u@example.com", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	f := &fixture{t: t, agent: t.TempDir(), root: t.TempDir()}
	git(t, f.root, "init", "-q")
	git(t, f.root, "config", "core.autocrlf", "false")
	f.write("a.txt", "one\n")
	f.write("dir/b.txt", "two\r\nlines\r\n")
	f.write(".gitignore", "*.log\n")
	git(t, f.root, "add", "-A")
	git(t, f.root, "commit", "-qm", "init")
	f.open()
	return f
}

func (f *fixture) open() {
	f.t.Helper()
	work, err := snapshots.OpenWorkspace(f.t.Context(), f.agent, append([]string{f.root}, f.dirs...), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.work = work
}

func (f *fixture) write(name, text string) {
	f.t.Helper()
	path := filepath.Join(f.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) remove(name string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.root, filepath.FromSlash(name))); err != nil {
		f.t.Fatal(err)
	}
}

// files are the project's files with their contents, without .git.
func (f *fixture) files() map[string]string {
	f.t.Helper()
	return contents(f.t, f.root, func(path string) bool { return path == ".git" })
}

func contents(t testing.TB, root string, skip func(string) bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if skip(rel) {
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			out[filepath.ToSlash(rel)] = "-> " + target
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// dotGit tells any write to the project's .git, even of a file's time. Only
// the time of an object may change: git renews it when the object is used
// again, which keeps it from being cleaned up.
func (f *fixture) dotGit() map[string]string {
	f.t.Helper()
	dotGit := filepath.Join(f.root, ".git")
	out := map[string]string{}
	err := filepath.WalkDir(dotGit, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Not entry.Info: on Windows that is the parent folder's listing,
		// whose times NTFS brings up to date only lazily.
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dotGit, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		stamp := info.Mode().String()
		if !strings.HasPrefix(rel, "objects/") {
			stamp += " " + info.ModTime().UTC().Format(time.RFC3339Nano)
		}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			stamp += " " + hex.EncodeToString(sum[:6])
		}
		out[rel] = stamp
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// sameGit fails the test with each entry of .git that differs from before.
func (f *fixture) sameGit(before map[string]string) {
	f.t.Helper()
	after := f.dotGit()
	var changed []string
	for name, was := range before {
		if now, ok := after[name]; !ok {
			changed = append(changed, name+": removed")
		} else if now != was {
			changed = append(changed, name+": "+was+" -> "+now)
		}
	}
	for name, now := range after {
		if _, ok := before[name]; !ok {
			changed = append(changed, name+": added "+now)
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		f.t.Fatalf("the project's .git was written to:\n%s", strings.Join(changed, "\n"))
	}
}

// turn records what change does as a tool call for request.
func (f *fixture) turn(request string, change func()) {
	f.t.Helper()
	window, err := f.work.Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	change()
	f.end(window, request)
}

// edit is turn for a tool that names the file it changes.
func (f *fixture) edit(request, path string, change func()) {
	f.t.Helper()
	window, err := f.work.BeginFiles(f.t.Context(), path)
	if err != nil {
		f.t.Fatal(err)
	}
	change()
	f.end(window, request)
}

func (f *fixture) end(window *snapshots.Window, request string) {
	f.t.Helper()
	f.turns++
	if err := window.End(f.t.Context(), snapshots.Edit{Request: request, Text: "do " + request, At: time.Now().Add(time.Duration(f.turns) * time.Millisecond)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) undo() snapshots.Plan {
	f.t.Helper()
	return f.apply(f.work.Undo)
}

func (f *fixture) redo() snapshots.Plan {
	f.t.Helper()
	return f.apply(f.work.Redo)
}

func (f *fixture) apply(plan func(context.Context) (snapshots.Plan, error)) snapshots.Plan {
	f.t.Helper()
	made, err := plan(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.work.Apply(f.t.Context(), made, true); err != nil {
		f.t.Fatal(err)
	}
	return made
}

func (f *fixture) want(files map[string]string) {
	f.t.Helper()
	got := f.files()
	for name, text := range files {
		if got[name] != text {
			f.t.Errorf("%s = %q, want %q", name, got[name], text)
		}
	}
	for name := range got {
		if _, ok := files[name]; !ok {
			f.t.Errorf("%s is there", name)
		}
	}
}

func TestUndoAndRedoPutBackEveryKindOfChange(t *testing.T) {
	f := newFixture(t)
	f.write("draft.txt", "the user's own, never added to git\n")
	f.write("gone/deep/c.txt", "c\n")
	before, dotGit := f.files(), f.dotGit()
	f.turn("1", func() {
		f.write("a.txt", "changed\n")
		f.write("dir/b.txt", "two\nlines\n")
		f.write("new/file.txt", "new\n")
		f.write("odd é name.txt", "odd\n")
		f.write("draft.txt", "rewritten\n")
		f.remove("gone/deep/c.txt")
		if runtime.GOOS != "windows" {
			f.write("odd \"name\"\t\n.txt", "odd\n")
			if err := os.Chmod(filepath.Join(f.root, ".gitignore"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("a.txt", filepath.Join(f.root, "link")); err != nil {
				t.Fatal(err)
			}
		}
	})
	after := f.files()
	plan := f.undo()
	f.want(before)
	if len(plan.Kept) != 0 || plan.Edit.Text != "do 1" || len(plan.Changes) < 6 {
		t.Fatalf("plan = %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(f.root, "new")); err == nil {
		t.Error("an empty directory stayed behind")
	}
	if info, err := os.Stat(filepath.Join(f.root, ".gitignore")); err != nil || runtime.GOOS != "windows" && info.Mode()&0o111 != 0 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if _, err := f.work.Undo(t.Context()); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("a second undo = %v", err)
	}
	f.redo()
	f.want(after)
	f.undo()
	f.want(before)
	f.sameGit(dotGit)
}

func TestUndoTakesBackAWholeRequestAndThenTheOneBefore(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "first\n") })
	middle := f.files()
	f.turn("2", func() { f.write("a.txt", "second\n"); f.write("x.txt", "x\n") })
	f.turn("2", func() { f.write("a.txt", "third\n") })
	if _, diff, err := f.work.Diff(t.Context()); err != nil || !strings.Contains(diff, "-first\n+third") || !strings.Contains(diff, "x.txt") {
		t.Fatalf("diff = %s, %v", diff, err)
	}
	f.open() // as after a restart
	f.undo()
	f.want(middle)
	f.undo()
	if got := f.files()["a.txt"]; got != "one\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

func TestUndoLeavesWhatTheUserChangedSince(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() {
		f.write("a.txt", "model\n")
		f.write("dir/b.txt", "model\n")
		f.write("new.txt", "model\n")
		f.write("gone.txt", "model\n")
	})
	f.write("a.txt", "model and the user\n")
	f.remove("gone.txt")
	f.write("mine.txt", "mine\n")
	plan := f.undo()
	if !slices.Equal(plan.Kept, []string{"a.txt", "gone.txt"}) {
		t.Fatalf("kept = %v", plan.Kept)
	}
	f.want(map[string]string{"a.txt": "model and the user\n", "dir/b.txt": "two\r\nlines\r\n", ".gitignore": "*.log\n", "mine.txt": "mine\n"})
}

func TestUndoLeavesAFileTheUserChangedBetweenTurns(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n"); f.write("dir/b.txt", "model\n") })
	f.write("a.txt", "the user\n")
	f.turn("1", func() { f.write("a.txt", "the user, then the model\n") })
	plan := f.undo()
	if !slices.Equal(plan.Kept, []string{"a.txt"}) || f.files()["a.txt"] != "the user, then the model\n" || f.files()["dir/b.txt"] != "two\r\nlines\r\n" {
		t.Fatalf("kept = %v, files = %q", plan.Kept, f.files())
	}
}

func TestApplyDoesNothingWhenAFileChangedMeanwhile(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n"); f.write("dir/b.txt", "model\n") })
	plan, err := f.work.Undo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.write("a.txt", "typed while the question was on screen\n")
	if err := f.work.Apply(t.Context(), plan, false); err == nil {
		t.Fatal("it overwrote the user's change")
	}
	if files := f.files(); files["a.txt"] != "typed while the question was on screen\n" || files["dir/b.txt"] != "model\n" {
		t.Fatalf("files = %q", files)
	}
	if plan := f.undo(); !slices.Equal(plan.Kept, []string{"a.txt"}) {
		t.Fatalf("the next undo kept %v", plan.Kept)
	}
}

func TestUndoCoversWhatMattersOfTheIgnoredFiles(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(filepath.Join(f.root, ".git", "info", "exclude"), []byte("private/\n.env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.write(".env", "KEY=mine\n")
	f.write("private/note", "mine")
	f.write("forced.log", "tracked although ignored\n")
	git(t, f.root, "add", "-f", "forced.log")
	before := f.files()
	f.turn("1", func() {
		f.write(".env", "KEY=model\n")
		f.write("forced.log", "model\n")
		f.write("build.log", "comes and goes")
		f.write("private/cache", "in an ignored directory")
	})
	f.edit("1", "private/note", func() { f.write("private/note", "model") })
	plan := f.undo()
	before["build.log"], before["private/cache"] = "comes and goes", "in an ignored directory"
	f.want(before)
	if len(plan.Changes) != 3 {
		t.Fatalf("changes = %+v", plan.Changes)
	}
}

func TestUndoSaysWhichFilesWereTooLarge(t *testing.T) {
	f := newFixture(t)
	huge := strings.Repeat("x", (50<<20)+1)
	f.write("same.bin", huge)
	f.turn("1", func() { f.write("huge.bin", huge); f.write("a.txt", "model\n") })
	plan := f.undo()
	if data, err := os.ReadFile(filepath.Join(f.root, "a.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("a.txt after undo = %q, %v", data, err)
	}
	if !slices.Equal(plan.Uncovered, []string{"huge.bin"}) {
		t.Fatalf("uncovered = %v", plan.Uncovered)
	}
	// A tool that names the file has it recorded all the same.
	f.edit("2", "huge.bin", func() { f.write("huge.bin", "small") })
	f.undo()
	if data, err := os.ReadFile(filepath.Join(f.root, "huge.bin")); err != nil || string(data) != huge {
		t.Fatalf("restored huge.bin = %d bytes, %v", len(data), err)
	}
}

func TestOnlyWhatHappensDuringATaskIsTheModels(t *testing.T) {
	f := newFixture(t)
	f.edit("1", "a.txt", func() {
		f.write("a.txt", "model\n")
		f.write("mine.txt", "the user, at the same moment\n")
	})
	f.write("dir/b.txt", "the user, between two calls\n")
	f.turn("1", func() { f.write("c.txt", "model\n") })
	f.write("a.txt", "model\n") // saved again, unchanged
	plan := f.undo()
	if len(plan.Changes) != 2 || len(plan.Kept) != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	f.want(map[string]string{"a.txt": "one\n", "dir/b.txt": "the user, between two calls\n", "mine.txt": "the user, at the same moment\n", ".gitignore": "*.log\n"})
}

func TestUndoCoversRepositoriesWithinAndAddedDirectories(t *testing.T) {
	f := newFixture(t)
	nested := filepath.Join(f.root, "nested")
	f.write("nested/n.txt", "n\n")
	git(t, nested, "init", "-q")
	git(t, nested, "add", "-A")
	git(t, nested, "commit", "-qm", "nested")
	added := t.TempDir()
	f.dirs = []string{added, filepath.Join(f.root, "dir")}
	other := filepath.Join(added, "o.txt")
	if err := os.WriteFile(other, []byte("o\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.open()
	before := f.files()
	f.edit("1", filepath.Join(nested, "n.txt"), func() { f.write("nested/n.txt", "model\n") })
	f.turn("1", func() {
		f.write("a.txt", "model\n")
		f.write("nested/deep/new.txt", "model\n")
		if err := os.WriteFile(other, []byte("model\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	_, diff, err := f.work.Diff(t.Context())
	if err != nil || !strings.Contains(diff, "+++ b/nested/deep/new.txt") || !strings.Contains(diff, "+++ b/a.txt") {
		t.Fatalf("diff = %s, %v", diff, err)
	}
	plan := f.undo()
	f.want(before)
	if data, err := os.ReadFile(other); err != nil || string(data) != "o\n" {
		t.Fatalf("the added directory has %q, %v", data, err)
	}
	var paths []string
	for _, change := range plan.Changes {
		paths = append(paths, change.Path)
	}
	slices.Sort(paths)
	if len(paths) != 4 || !slices.Contains(paths, "nested/n.txt") || !slices.ContainsFunc(paths, filepath.IsAbs) {
		t.Fatalf("paths = %v", paths)
	}
	f.redo()
	if f.files()["nested/deep/new.txt"] != "model\n" {
		t.Fatal("redo left the repository within out")
	}
}

func TestUndoOfNamedFilesReachesARepositoryWithin(t *testing.T) {
	f := newFixture(t)
	f.write("sub/c.txt", "c\n")
	git(t, filepath.Join(f.root, "sub"), "init", "-q")
	outside := filepath.Join(t.TempDir(), "d.txt")
	window, err := f.work.BeginFiles(t.Context(), outside, filepath.Join(f.root, "a.txt"), filepath.Join(f.root, "sub", "c.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("a.txt", "model a\n")
	f.write("sub/c.txt", "model c\n")
	f.end(window, "1")
	f.undo()
	for name, want := range map[string]string{"a.txt": "one\n", "sub/c.txt": "c\n"} {
		if got := f.files()[name]; got != want {
			t.Errorf("%s = %q, want %q, as each named file is recorded in its own repository", name, got, want)
		}
	}
}

func TestNamedFilesAllOutsideTheWorkspaceOpenNoWindow(t *testing.T) {
	f := newFixture(t)
	window, err := f.work.BeginFiles(t.Context(), filepath.Join(t.TempDir(), "d.txt"))
	if err != nil || window != nil {
		t.Errorf("window = %v, %v, want none, as nothing there can be recorded", window, err)
	}
}

func TestUndoWithoutGit(t *testing.T) {
	testkit.RequireGit(t)
	f := &fixture{t: t, agent: t.TempDir(), root: t.TempDir()}
	f.write("a.txt", "one\n")
	f.write("node_modules/x/index.js", "dependency")
	f.open()
	before := f.files()
	f.turn("1", func() {
		f.write("a.txt", "model\n")
		f.write("b/new.txt", "model\n")
		f.write("node_modules/x/index.js", "updated")
	})
	f.undo()
	before["node_modules/x/index.js"] = "updated"
	f.want(before)
	if _, err := os.Stat(filepath.Join(f.root, ".git")); err == nil {
		t.Fatal("it made a repository in the project")
	}
	// The project gets a repository; what was recorded before goes on.
	f.turn("2", func() { f.write("a.txt", "second\n") })
	git(t, f.root, "init", "-q")
	f.open()
	f.undo()
	if f.files()["a.txt"] != "one\n" {
		t.Fatalf("a.txt = %q", f.files()["a.txt"])
	}
}

func TestTheHomeDirectoryIsRecordedOnlyWhereAToolWrites(t *testing.T) {
	testkit.RequireGit(t)
	f := &fixture{t: t, agent: t.TempDir(), root: t.TempDir()}
	t.Setenv("HOME", filepath.Join(f.root, "user"))
	t.Setenv("USERPROFILE", filepath.Join(f.root, "user"))
	f.write("user/secret", "never read")
	f.write("user/a.txt", "one\n")
	f.open()
	f.turn("1", func() { f.write("user/secret", "changed by a command") })
	if _, err := f.work.Undo(t.Context()); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("the home directory was scanned: %v", err)
	}
	f.edit("1", "user/a.txt", func() { f.write("user/a.txt", "model\n") })
	f.undo()
	if f.files()["user/a.txt"] != "one\n" {
		t.Fatalf("files = %v", f.files())
	}
}

// staged lists the staged changes and those that are not.
func (f *fixture) staged() string {
	return git(f.t, f.root, "status", "--porcelain")
}

func TestUndoTakesBackCommits(t *testing.T) {
	f := newFixture(t)
	f.write("staged.txt", "staged by the user\n")
	git(t, f.root, "add", "staged.txt")
	f.write("dir/b.txt", "not staged\n")
	before, head, status := f.files(), git(t, f.root, "rev-parse", "HEAD"), f.staged()
	f.edit("1", "a.txt", func() { f.write("a.txt", "model\n") })
	f.turn("1", func() { git(t, f.root, "commit", "-qam", "first by the model") })
	f.turn("1", func() {
		f.write("new.txt", "model\n")
		git(t, f.root, "add", "-A")
		git(t, f.root, "commit", "-qm", "second by the model")
	})
	after, tip := f.files(), git(t, f.root, "rev-parse", "HEAD")
	plan := f.undo()
	if len(plan.Commits) != 2 || !strings.HasSuffix(plan.Commits[0], "second by the model") || len(plan.Notes) != 0 {
		t.Fatalf("commits = %q, notes = %q", plan.Commits, plan.Notes)
	}
	f.want(before)
	if git(t, f.root, "rev-parse", "HEAD") != head || f.staged() != status {
		t.Fatalf("HEAD = %s, status:\n%s\nwant:\n%s", git(t, f.root, "rev-parse", "HEAD"), f.staged(), status)
	}
	git(t, f.root, "fsck", "--strict")
	f.redo()
	f.want(after)
	if git(t, f.root, "rev-parse", "HEAD") != tip || f.staged() != "" {
		t.Fatalf("after redo: status %q", f.staged())
	}
}

func TestUndoTakesBackTheFirstCommitOfARepository(t *testing.T) {
	testkit.RequireGit(t)
	f := &fixture{t: t, agent: t.TempDir(), root: t.TempDir()}
	git(t, f.root, "init", "-q")
	f.write("a.txt", "one\n")
	f.open()
	f.turn("1", func() { git(t, f.root, "add", "-A"); git(t, f.root, "commit", "-qm", "init") })
	f.undo()
	if f.staged() != "?? a.txt" {
		t.Fatalf("status = %q", f.staged())
	}
	f.redo()
	if f.staged() != "" || git(t, f.root, "log", "--format=%s") != "init" {
		t.Fatalf("status = %q", f.staged())
	}
}

func TestUndoLeavesCommitsItCannotTakeBack(t *testing.T) {
	for name, after := range map[string]func(t *testing.T, root string){
		"pushed already":       func(t *testing.T, root string) { git(t, root, "update-ref", "refs/remotes/origin/main", "HEAD") },
		"the branch moved on":  func(t *testing.T, root string) { git(t, root, "commit", "-q", "--allow-empty", "-m", "the user's") },
		"the branch moved on ": func(t *testing.T, root string) { git(t, root, "checkout", "-q", "-b", "other") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.turn("1", func() { f.write("a.txt", "model\n"); git(t, f.root, "commit", "-qam", "by the model") })
			after(t, f.root)
			tip := git(t, f.root, "rev-parse", "HEAD")
			plan := f.undo()
			if len(plan.Commits) != 0 || len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], strings.TrimSpace(name)) {
				t.Fatalf("commits = %q, notes = %q", plan.Commits, plan.Notes)
			}
			if f.files()["a.txt"] != "one\n" || git(t, f.root, "rev-parse", "HEAD") != tip {
				t.Fatal("the files stayed, or the commits did not")
			}
		})
	}
	f := newFixture(t)
	f.turn("1", func() { git(t, f.root, "checkout", "-q", "-b", "other"); f.write("a.txt", "model\n") })
	if plan := f.undo(); len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "switched branches") {
		t.Fatalf("notes = %q", plan.Notes)
	}
}

func TestEmptyGitDirectoryDoesNotOwnDescendants(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", "child"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := snapshots.Open(t.Context(), t.TempDir(), filepath.Join(root, "child"), nil); !errors.Is(err, snapshots.ErrNoRepository) {
		t.Fatalf("want no repository, got %v", err)
	}
}

func TestOpenNeedsARepository(t *testing.T) {
	testkit.RequireGit(t)
	agent := t.TempDir()
	if _, err := snapshots.Open(t.Context(), agent, t.TempDir(), nil); !errors.Is(err, snapshots.ErrNoRepository) {
		t.Fatalf("err = %v", err)
	}
	if entries, err := os.ReadDir(agent); err != nil || len(entries) != 0 {
		t.Fatalf("left %v, %v", entries, err)
	}
}

func TestWithHeadChecksOutTheCommitWithoutTouchingGit(t *testing.T) {
	f := newFixture(t)
	f.write("a.txt", "not committed\n")
	f.write("untracked.txt", "x")
	dotGit := f.dotGit()
	var dir string
	for range 2 {
		if err := snapshots.WithHead(t.Context(), f.agent, f.root, nil, func(at string) error {
			dir = at
			got := contents(t, at, func(string) bool { return false })
			delete(got, ".git")
			if len(got) != 3 || got["a.txt"] != "one\n" || got["dir/b.txt"] != "two\r\nlines\r\n" {
				t.Errorf("files = %q", got)
			}
			if log := git(t, at, "log", "--format=%s"); log != "init" {
				t.Errorf("log = %q", log)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the checkout stayed behind")
	}
	f.sameGit(dotGit)
}

func TestWithHeadNeedsACommit(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	git(t, root, "init", "-q")
	err := snapshots.WithHead(t.Context(), t.TempDir(), root, nil, func(string) error { t.Error("it ran"); return nil })
	if !errors.Is(err, snapshots.ErrNoHead) {
		t.Fatalf("err = %v", err)
	}
}

func TestTidyForgetsOldEditsAndGoneProjects(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n") })
	now, day := time.Now(), 24*time.Hour
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now, 30*day, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.work.Undo(t.Context()); err != nil {
		t.Fatalf("a recent edit is gone: %v", err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now.Add(31*day), 30*day, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.work.Undo(t.Context()); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("an old edit is there: %v", err)
	}
	if err := os.RemoveAll(f.root); err != nil {
		t.Fatal(err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now.Add(62*day), 30*day, 0); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(snapshots.Dir(f.agent)); err != nil || len(entries) != 0 {
		t.Fatalf("left %v, %v", entries, err)
	}
}

func (f *fixture) looseObjects() int {
	f.t.Helper()
	loose, err := filepath.Glob(filepath.Join(snapshots.Dir(f.agent), "*", "files.git", "objects", "??", "*"))
	if err != nil {
		f.t.Fatal(err)
	}
	return len(loose)
}

func TestTidyPacksWhatNoEditNeedsAndGoneProjects(t *testing.T) {
	if !gitrepo.MayUseCLI() {
		t.Skip("only the git program packs")
	}
	f := newFixture(t)
	for i := range 20 {
		f.turn("1", func() { f.write("a.txt", strings.Repeat("line\n", 500+i)) })
	}
	if f.looseObjects() == 0 {
		t.Fatal("nothing to pack")
	}
	keep := 30 * 24 * time.Hour
	if err := snapshots.Tidy(t.Context(), f.agent, nil, time.Now(), keep, 0); err != nil {
		t.Fatal(err)
	}
	if left := f.looseObjects(); left != 0 {
		t.Fatalf("%d objects are still files of their own", left)
	}
	f.undo()
	if got := f.files()["a.txt"]; got != "one\n" {
		t.Fatalf("a.txt = %.20q after packing and an undo", got)
	}
	f.turn("2", func() { f.write("a.txt", "last\n") })
	if err := os.Rename(f.root, f.root+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, time.Now(), keep, 0); err != nil {
		t.Fatal(err)
	}
	if left := f.looseObjects(); left != 0 {
		t.Fatalf("%d objects of a project that moved are still files of their own", left)
	}
	if err := os.Rename(f.root+"-moved", f.root); err != nil {
		t.Fatal(err)
	}
	f.undo()
	if got := f.files()["a.txt"]; got != "one\n" {
		t.Fatalf("a.txt = %.20q after the project came back and an undo", got)
	}
}

func TestTidyForcedToPureGoLeavesLooseObjectsOfALiveProject(t *testing.T) {
	t.Setenv(gitrepo.ModeEnv, "go")
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n") })
	if f.looseObjects() == 0 {
		t.Fatal("nothing to pack")
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, time.Now(), 30*24*time.Hour, 0); err != nil {
		t.Fatalf("Tidy without the git program should succeed: %v", err)
	}
	if f.looseObjects() == 0 {
		t.Fatal("objects were packed, want them loose as the git program must not run")
	}
}

func TestTidyForcedToPureGoLeavesLooseObjectsOfAMovedProject(t *testing.T) {
	t.Setenv(gitrepo.ModeEnv, "go")
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n") })
	if f.looseObjects() == 0 {
		t.Fatal("nothing to pack")
	}
	if err := os.Rename(f.root, f.root+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, time.Now(), 30*24*time.Hour, 0); err != nil {
		t.Fatalf("Tidy of a moved project without the git program should succeed: %v", err)
	}
	if f.looseObjects() == 0 {
		t.Fatal("objects were packed, want them loose as the git program must not run")
	}
}

func TestBuiltProgramsAreNotRecorded(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() {
		f.write("a.txt", "model\n")
		f.write("app", "\x7fELF"+strings.Repeat("x", 2<<20))
	})
	objects, err := filepath.Glob(filepath.Join(snapshots.Dir(f.agent), "*", "files.git", "objects", "??", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		if out := git(t, filepath.Dir(filepath.Dir(filepath.Dir(object))), "cat-file", "-s", filepath.Base(filepath.Dir(object))+filepath.Base(object)); len(out) > 6 {
			t.Fatalf("an object of %s bytes was recorded", out)
		}
	}
	f.undo()
	if got := f.files(); got["a.txt"] != "one\n" || got["app"] == "" {
		t.Fatalf("after the undo: a.txt = %q, app there = %v", got["a.txt"], got["app"] != "")
	}
}

func BenchmarkWatchCommand(b *testing.B) {
	f := newFixture(b)
	for b.Loop() {
		f.turn("1", func() {})
	}
}

func BenchmarkWatchEdit(b *testing.B) {
	f := newFixture(b)
	for b.Loop() {
		f.edit("1", "a.txt", func() {})
	}
}

func plainFixture(t *testing.T) *fixture {
	t.Helper()
	testkit.RequireGit(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Ada L\n\temail = ada@example.com\n[init]\n\tdefaultBranch = trunk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, agent: t.TempDir(), root: t.TempDir()}
}

func (f *fixture) writeAt(name, text string, at time.Time) {
	f.t.Helper()
	f.write(name, text)
	if err := os.Chtimes(filepath.Join(f.root, filepath.FromSlash(name)), at, at); err != nil {
		f.t.Fatal(err)
	}
}

func TestADirectoryBecomesARepositoryWithItsHistory(t *testing.T) {
	f := plainFixture(t)
	now := time.Now().Truncate(time.Second)
	at := func(hours int) time.Time { return now.Add(time.Duration(hours) * time.Hour) }
	f.writeAt("a.txt", "one\n", at(-50))
	f.writeAt("crlf.txt", "one\r\n", at(-60))
	f.writeAt("key.pem", "secret", at(-60))
	f.write("node_modules/x.js", "dependency")
	f.open()
	turn := func(hours int, request, name, text string) {
		window, err := f.work.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.write(name, text)
		if err := window.End(t.Context(), snapshots.Edit{Request: request, Text: request, At: at(hours)}); err != nil {
			t.Fatal(err)
		}
	}
	turn(-48, "Add a greeting\nand be nice", "a.txt", "hello\n")
	turn(-47, "/workflow-next", "b.txt", "b\n")
	f.writeAt("a.txt", "hello, by hand\n", at(-30))
	turn(-29, "Add c", "c.txt", "c\n")
	turn(-28, "a mistake", "c.txt", "oops\n")
	f.undo()
	f.writeAt("last.txt", "last\n", at(-1))

	history, err := f.work.History(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	if err := history.Inspect(t.Context(), func(path string, data []byte) { seen[path+"="+string(data)]++ }); err != nil {
		t.Fatal(err)
	}
	if seen["a.txt=one\n"] != 1 || seen["a.txt=hello\n"] != 1 || seen["key.pem=secret"] != 1 || seen["c.txt=oops\n"] != 0 {
		t.Fatalf("inspected %v", seen)
	}
	files := f.files()
	made, err := f.work.Adopt(t.Context(), history, []string{"key.pem"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Ada L ada@example.com " + at(-50).Format(time.RFC3339) + " Initial files",
		"Ada L ada@example.com " + at(-48).Format(time.RFC3339) + " Add a greeting",
		"Ada L ada@example.com " + at(-47).Format(time.RFC3339) + " Change files",
		"Ada L ada@example.com " + at(-30).Format(time.RFC3339) + " Change files by hand",
		"Ada L ada@example.com " + at(-29).Format(time.RFC3339) + " Add c",
	}
	log := strings.Split(git(t, f.root, "log", "--reverse", "--format=%an %ae %aI %s"), "\n")
	if len(log) != 7 || !slices.Equal(log[:5], want) || log[5] != "Ada L ada@example.com "+at(-1).Format(time.RFC3339)+" Change files by hand" || !strings.HasSuffix(log[6], "Ignore what does not belong in the repository") || len(made) != 7 {
		t.Fatalf("log:\n%s\nwant:\n%s", strings.Join(log, "\n"), strings.Join(want, "\n"))
	}
	if git(t, f.root, "log", "--format=%cI", "-1", "--skip=5") != at(-48).Format(time.RFC3339) || git(t, f.root, "symbolic-ref", "HEAD") != "refs/heads/trunk" {
		t.Fatal("the commit date or the branch is wrong")
	}
	files[".gitignore"] = "node_modules/\n/key.pem\n"
	f.want(files)
	if f.staged() != "" {
		t.Fatalf("status = %q", f.staged())
	}
	if all := git(t, f.root, "log", "--all", "--name-only", "--format="); strings.Contains(all, "key.pem") || strings.Contains(all, "node_modules") {
		t.Fatalf("history has %s", all)
	}
	git(t, f.root, "fsck", "--strict")
	if refs := git(t, f.root, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/trunk" {
		t.Fatalf("refs = %s", refs)
	}
	// Undo goes on as before, with commits now.
	f.turn("later", func() { f.write("a.txt", "model\n"); git(t, f.root, "commit", "-qam", "by the model") })
	if plan := f.undo(); len(plan.Commits) != 1 || f.files()["a.txt"] != "hello, by hand\n" {
		t.Fatalf("plan = %+v", plan)
	}
	if _, err := f.work.History(t.Context()); !errors.Is(err, snapshots.ErrRepository) {
		t.Fatalf("err = %v", err)
	}
}

func TestAdoptLeavesTheDirectoryAsItWasWhenItFails(t *testing.T) {
	f := plainFixture(t)
	f.write("a.txt", "one\n")
	f.write(".gitignore", "*.log")
	f.open()
	before := f.files()
	history, err := f.work.History(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".gitconfig")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.work.Adopt(t.Context(), history, []string{"a.txt"}); !errors.Is(err, snapshots.ErrNoIdentity) {
		t.Fatalf("err = %v", err)
	}
	// A template that cannot be read fails git init itself.
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), []byte("[user]\n\tname = A\n\temail = a@example.com\n[init]\n\tdefaultBranch = \"not a branch..\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.work.Adopt(t.Context(), history, []string{"a.txt"}); err == nil {
		t.Fatal("it did not fail")
	}
	f.want(before)
	if _, err := os.Stat(filepath.Join(f.root, ".git")); err == nil {
		t.Fatal("a .git was left")
	}
}

// What a call changed and may not keep goes back as it was: changed, new and
// removed files alike, and what it may keep stays.
func TestPutBackTakesBackWhatACallMayNotChange(t *testing.T) {
	f := newFixture(t)
	f.write("gone.txt", "gone\n")
	before := f.files()
	window, err := f.work.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.write("a.txt", "changed by the model\n")
	f.write("new.txt", "made by the model\n")
	f.remove("gone.txt")
	f.write("cover.out", "a by-product\n")
	f.write("run.log", "ignored\n")
	var asked []string
	put, err := window.PutBack(t.Context(), func(path string) bool {
		asked = append(asked, path)
		return filepath.Base(path) == "cover.out"
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(put) != 3 || len(asked) != 4 {
		t.Fatalf("put back %q, asked about %q", put, asked)
	}
	want := before
	want["cover.out"], want["run.log"] = "a by-product\n", "ignored\n"
	f.want(want)
}

// Since names what changed after a mark, whether Git tracks it or not.
func TestSinceAMark(t *testing.T) {
	f := newFixture(t)
	repo, err := snapshots.Open(t.Context(), f.agent, f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	mark, err := repo.Mark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.write("a.txt", "changed\n")
	f.write("added.txt", "fresh\n")
	changes, err := repo.Since(t.Context(), mark)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]byte{}
	for _, c := range changes {
		got[c.Path] = c.Status
	}
	if len(got) != 2 || got["a.txt"] != 'M' || got["added.txt"] != 'A' {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestWithHeadPreservesNestedProject(t *testing.T) {
	f := newFixture(t)
	f.write("dir/b.txt", "local edit")
	err := snapshots.WithHead(t.Context(), f.agent, filepath.Join(f.root, "dir"), nil, func(at string) error {
		b, err := os.ReadFile(filepath.Join(at, "b.txt"))
		if err == nil && string(b) != "two\r\nlines\r\n" {
			t.Fatalf("got %q", b)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
