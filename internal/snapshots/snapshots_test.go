package snapshots_test

import (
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

	"github.com/sonroyaalmerol/endmin-cli/internal/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type fixture struct {
	t     testing.TB
	agent string
	root  string
	repo  *snapshots.Repo
	turns int
}

func git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=u", "-c", "user.email=u@example.com", "-c", "commit.gpgsign=false"}, args...)...)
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
	repo, err := snapshots.Open(f.t.Context(), f.agent, filepath.Join(f.root), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.repo = repo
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
func (f *fixture) dotGit() string {
	f.t.Helper()
	sum := sha256.New()
	err := filepath.WalkDir(filepath.Join(f.root, ".git"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sum.Write([]byte(path + info.Mode().String()))
		if !strings.Contains(filepath.ToSlash(path), "/.git/objects/") {
			sum.Write([]byte(info.ModTime().String()))
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		sum.Write(data)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// turn records what change does as an edit for request.
func (f *fixture) turn(request string, change func()) {
	f.t.Helper()
	before := f.take()
	change()
	f.turns++
	recorded, err := f.repo.Record(f.t.Context(), before, f.take(), snapshots.Edit{Request: request, Text: "do " + request, At: time.Now().Add(time.Duration(f.turns) * time.Millisecond)})
	if err != nil || !recorded {
		f.t.Fatalf("record = %v, %v", recorded, err)
	}
}

func (f *fixture) take() string {
	f.t.Helper()
	tree, err := f.repo.Take(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return tree
}

func (f *fixture) undo() snapshots.Plan {
	f.t.Helper()
	plan, err := f.repo.Undo(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.repo.Apply(f.t.Context(), plan); err != nil {
		f.t.Fatal(err)
	}
	return plan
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
	if _, err := f.repo.Undo(t.Context()); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("a second undo = %v", err)
	}
	redo, err := f.repo.Redo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Apply(t.Context(), redo); err != nil {
		t.Fatal(err)
	}
	f.want(after)
	f.undo()
	f.want(before)
	if f.dotGit() != dotGit {
		t.Fatal("the project's .git was written to")
	}
}

func TestUndoTakesBackAWholeRequestAndThenTheOneBefore(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "first\n") })
	middle := f.files()
	f.turn("2", func() { f.write("a.txt", "second\n"); f.write("x.txt", "x\n") })
	f.turn("2", func() { f.write("a.txt", "third\n") })
	if _, diff, err := f.repo.Diff(t.Context()); err != nil || !strings.Contains(diff, "-first\n+third") || !strings.Contains(diff, "x.txt") {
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
	plan, err := f.repo.Undo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.write("a.txt", "typed while the question was on screen\n")
	if err := f.repo.Apply(t.Context(), plan); err == nil {
		t.Fatal("it overwrote the user's change")
	}
	if files := f.files(); files["a.txt"] != "typed while the question was on screen\n" || files["dir/b.txt"] != "model\n" {
		t.Fatalf("files = %q", files)
	}
	if plan := f.undo(); !slices.Equal(plan.Kept, []string{"a.txt"}) {
		t.Fatalf("the next undo kept %v", plan.Kept)
	}
}

func TestSnapshotsSkipIgnoredNestedAndHugeFiles(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(filepath.Join(f.root, ".git", "info", "exclude"), []byte("private/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.write("forced.log", "tracked although ignored\n")
	git(t, f.root, "add", "-f", "forced.log")
	before := f.take()
	f.write("x.log", "ignored")
	f.write("private/key", "ignored")
	f.write("huge.bin", strings.Repeat("x", 21<<20))
	nested := filepath.Join(f.root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, nested, "init", "-q")
	git(t, nested, "commit", "-q", "--allow-empty", "-m", "x")
	if after := f.take(); after != before {
		changes, err := f.repo.Changes(t.Context(), before, after)
		t.Fatalf("changes = %+v, %v", changes, err)
	}
	f.write("forced.log", "changed\n")
	changes, err := f.repo.Changes(t.Context(), before, f.take())
	if err != nil || len(changes) != 1 || changes[0] != (snapshots.Change{Path: "forced.log", Status: 'M', Added: 1, Removed: 1}) {
		t.Fatalf("changes = %+v, %v", changes, err)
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
	if f.dotGit() != dotGit {
		t.Fatal("the project's .git was written to")
	}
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

func TestSideEnvKeepsNewObjectsOutOfTheProject(t *testing.T) {
	f := newFixture(t)
	f.write("a.txt", "changed\n")
	env, err := f.repo.SideEnv(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	dotGit := f.dotGit()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=u", "-c", "user.email=u@example.com"}, args...)...)
		cmd.Dir, cmd.Env = f.root, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	ref := run("stash", "create")
	f.write("a.txt", "changed again\n")
	if diff := run("diff", ref); !strings.Contains(diff, "-changed\n+changed again") {
		t.Fatalf("diff = %s", diff)
	}
	if f.dotGit() != dotGit {
		t.Fatal("the project's .git was written to")
	}
}

func TestTidyForgetsOldEditsAndGoneProjects(t *testing.T) {
	f := newFixture(t)
	f.turn("1", func() { f.write("a.txt", "model\n") })
	now, day := time.Now(), 24*time.Hour
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now, 30*day); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Undo(t.Context()); err != nil {
		t.Fatalf("a recent edit is gone: %v", err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now.Add(31*day), 30*day); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Undo(t.Context()); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("an old edit is there: %v", err)
	}
	if err := os.RemoveAll(f.root); err != nil {
		t.Fatal(err)
	}
	if err := snapshots.Tidy(t.Context(), f.agent, nil, now.Add(62*day), 30*day); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(snapshots.Dir(f.agent)); err != nil || len(entries) != 0 {
		t.Fatalf("left %v, %v", entries, err)
	}
}

func BenchmarkTakeUnchanged(b *testing.B) {
	f := newFixture(b)
	f.take()
	for b.Loop() {
		f.take()
	}
}
