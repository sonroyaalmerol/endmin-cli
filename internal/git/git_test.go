package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var identity = []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}

// fixture is a repository made with the git program, with every kind of
// change: staged, unstaged, new, deleted, ignored.
func fixture(t *testing.T) string {
	t.Helper()
	if !Installed() {
		t.Skip("comparing with git needs git")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), identity...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("a.txt", "one\ntwo\nthree\n")
	write("dir/b.txt", "bee\n")
	write("gone.txt", "soon gone\n")
	write(".gitignore", "*.log\n")
	git("add", ".")
	git("commit", "-q", "-m", "feat: first")
	write("a.txt", "one\n2\nthree\nfour\n")
	git("add", "a.txt")
	write("dir/b.txt", "bee\nsea\n")
	write("dir/new.txt", "new\n")
	write("run.log", "ignored\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	git("tag", "v1", "HEAD")
	return dir
}

func both(dir string) (cli, gogit *Git) {
	cli = Open(dir, WithEnv(append(os.Environ(), identity...)))
	cli.cli = true
	gogit = Open(dir, WithEnv(append(os.Environ(), identity...)))
	gogit.cli = false
	return cli, gogit
}

func same[T any](t *testing.T, what string, a, b T, errA, errB error) {
	t.Helper()
	if errA != nil || errB != nil {
		t.Fatalf("%s: git %v, go-git %v", what, errA, errB)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s:\n git    %#v\n go-git %#v", what, a, b)
	}
}

func TestGoGitAnswersAsGitDoes(t *testing.T) {
	dir := fixture(t)
	cli, gogit := both(dir)
	ctx := context.Background()

	a, errA := cli.Toplevel(ctx)
	b, errB := gogit.Toplevel(ctx)
	resolved, _ := filepath.EvalSymlinks(a)
	other, _ := filepath.EvalSymlinks(b)
	same(t, "toplevel", resolved, other, errA, errB)

	cd1, errA := cli.CommonDir(ctx)
	cd2, errB := gogit.CommonDir(ctx)
	r1, _ := filepath.EvalSymlinks(cd1)
	r2, _ := filepath.EvalSymlinks(cd2)
	same(t, "common dir", r1, r2, errA, errB)

	h1, errA := cli.Head(ctx)
	h2, errB := gogit.Head(ctx)
	same(t, "head", h1, h2, errA, errB)

	b1, errA := cli.Branch(ctx)
	b2, errB := gogit.Branch(ctx)
	same(t, "branch", b1, b2, errA, errB)

	s1, errA := cli.Status(ctx)
	s2, errB := gogit.Status(ctx)
	same(t, "status", s1, s2, errA, errB)

	s1, errA = cli.Status(ctx, "dir")
	s2, errB = gogit.Status(ctx, "dir")
	same(t, "status of dir", s1, s2, errA, errB)

	u1, errA := cli.Untracked(ctx)
	u2, errB := gogit.Untracked(ctx)
	same(t, "untracked", u1, u2, errA, errB)

	f1, errA := cli.Files(ctx)
	f2, errB := gogit.Files(ctx)
	slices.Sort(f1)
	same(t, "files", f1, f2, errA, errB)

	for _, opts := range []DiffOptions{{}, {Cached: true}, {From: "HEAD"}, {From: "HEAD", Paths: []string{"dir"}}} {
		d1, errA := cli.DiffStat(ctx, opts)
		d2, errB := gogit.DiffStat(ctx, opts)
		same(t, "diff stat "+opts.From+" "+strings.Join(opts.Paths, ","), d1, d2, errA, errB)
		text, err := gogit.Diff(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		if len(d2) > 0 && !strings.Contains(text, "diff --git a/") {
			t.Errorf("go-git diff %+v: %q", opts, text)
		}
	}

	l1, errA := cli.Log(ctx, "", 5)
	l2, errB := gogit.Log(ctx, "", 5)
	same(t, "log", l1, l2, errA, errB)

	c1, errA := cli.FileAt(ctx, "HEAD", "dir/b.txt")
	c2, errB := gogit.FileAt(ctx, "HEAD", "dir/b.txt")
	same(t, "file at HEAD", string(c1), string(c2), errA, errB)

	show, err := gogit.Show(ctx, "HEAD", true)
	if err != nil || !strings.Contains(show, "feat: first") || !strings.Contains(show, "a.txt") {
		t.Errorf("show = %q, %v", show, err)
	}

	rc1, errA := cli.ResolveCommit(ctx, "HEAD")
	rc2, errB := gogit.ResolveCommit(ctx, "HEAD")
	same(t, "resolve commit", rc1, rc2, errA, errB)
	if _, err := cli.ResolveCommit(ctx, "HEAD:a.txt"); err == nil {
		t.Error("ResolveCommit accepted a path")
	}
	if _, err := gogit.ResolveCommit(ctx, "HEAD:a.txt"); err == nil {
		t.Error("go-git ResolveCommit accepted a path")
	}
	blob, err := cli.run(ctx, "rev-parse", "HEAD:a.txt")
	if err != nil {
		t.Fatal(err)
	}
	blobHash := strings.TrimSpace(string(blob))
	if _, err := cli.ResolveCommit(ctx, blobHash); err == nil {
		t.Error("ResolveCommit accepted a blob")
	}
	if _, err := gogit.ResolveCommit(ctx, blobHash); err == nil {
		t.Error("go-git ResolveCommit accepted a blob")
	}

	head1, st1, errA := cli.ShowStat(ctx, "HEAD")
	head2, st2, errB := gogit.ShowStat(ctx, "HEAD")
	same(t, "show stat header", head1, head2, errA, errB)
	same(t, "show stat files", st1, st2, errA, errB)
}

func diverged(t *testing.T) string {
	t.Helper()
	dir := fixture(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), identity...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) {
		t.Helper()
		run("add", "-A")
		run("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", message)
	}
	commit("feat: second")
	run("checkout", "-q", "-b", "side", "HEAD~1")
	write("side.txt", "side\n")
	commit("feat: side")
	run("checkout", "-q", "main")
	write("a.txt", "one\n2\nthree\nfour\nfive\n")
	commit("feat: third")
	return dir
}

func TestDiffTwoDotRangesMatchGit(t *testing.T) {
	dir := diverged(t)
	cli, gogit := both(dir)
	ctx := context.Background()
	for _, ref := range []string{"HEAD~2..HEAD", "HEAD~1..", "..side", "..HEAD"} {
		d1, errA := cli.DiffStat(ctx, DiffOptions{From: ref})
		d2, errB := gogit.DiffStat(ctx, DiffOptions{From: ref})
		same(t, "diff stat "+ref, d1, d2, errA, errB)
		text, err := gogit.Diff(ctx, DiffOptions{From: ref})
		if err != nil {
			t.Fatal(ref, err)
		}
		if len(d2) > 0 && !strings.Contains(text, "diff --git a/") {
			t.Errorf("go-git diff %s: %q", ref, text)
		}
	}
	want := []FileStat{{Path: "a.txt", Added: 1}}
	got, err := gogit.DiffStat(ctx, DiffOptions{From: "HEAD~1.."})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("diff stat HEAD~1.. = %+v, %v; want %+v", got, err, want)
	}
}

func TestDiffThreeDotRangeUsesMergeBase(t *testing.T) {
	dir := diverged(t)
	cli, gogit := both(dir)
	ctx := context.Background()
	for _, ref := range []string{"main...side", "side...main"} {
		d1, errA := cli.DiffStat(ctx, DiffOptions{From: ref})
		d2, errB := gogit.DiffStat(ctx, DiffOptions{From: ref})
		same(t, "diff stat "+ref, d1, d2, errA, errB)
		text, err := gogit.Diff(ctx, DiffOptions{From: ref})
		if err != nil {
			t.Fatal(ref, err)
		}
		if len(d2) > 0 && !strings.Contains(text, "diff --git a/") {
			t.Errorf("go-git diff %s: %q", ref, text)
		}
	}
	want := []FileStat{{Path: "side.txt", Added: 1}}
	got, err := gogit.DiffStat(ctx, DiffOptions{From: "main...side"})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("diff stat main...side = %+v, %v; want %+v", got, err, want)
	}
	text, err := gogit.Diff(ctx, DiffOptions{From: "main...side"})
	if err != nil || !strings.Contains(text, "+side") || strings.Contains(text, "a.txt") {
		t.Errorf("go-git diff main...side = %q, %v; want only side.txt added", text, err)
	}
	got, err = gogit.DiffStat(ctx, DiffOptions{From: "side...main"})
	if err != nil || !slices.ContainsFunc(got, func(stat FileStat) bool { return stat.Path == "a.txt" }) {
		t.Errorf("diff stat side...main = %+v, %v; want a.txt from main", got, err)
	}
}

func TestShowStatPassesARangeRefWithoutACommitSuffix(t *testing.T) {
	var calls [][]string
	g := Open(t.TempDir(), WithExec(func(_ context.Context, _ string, _ []string, _ []byte, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if slices.Contains(args, "--numstat") {
			return []byte("1\t0\tmain.go\x00"), nil
		}
		return []byte("commit abc\nAuthor: t <t@t>\n\n    first\n"), nil
	}))
	_, stats, err := g.ShowStat(t.Context(), "HEAD~1..HEAD")
	if err != nil || len(stats) != 1 || stats[0].Path != "main.go" {
		t.Fatalf("ShowStat = %+v, %v; want one stat for main.go", stats, err)
	}
	if len(calls) != 2 || !slices.Contains(calls[1], "HEAD~1..HEAD") || slices.Contains(calls[1], "HEAD~1..HEAD^{commit}") {
		t.Fatalf("ShowStat numstat args = %v; want the range ref passed without a ^{commit} suffix", calls)
	}
}

func TestShowStatReadsAnAnnotatedTag(t *testing.T) {
	for _, useCLI := range []bool{true, false} {
		dir := fixture(t)
		cmd := exec.Command("git", "tag", "-a", "v2", "-m", "release\twith tab", "HEAD")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), identity...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git tag: %v %s", err, out)
		}
		cli, gogit := both(dir)
		g := gogit
		if useCLI {
			g = cli
		}
		header, stats, err := g.ShowStat(context.Background(), "v2")
		if err != nil {
			t.Fatal(useCLI, err)
		}
		if !strings.Contains(header, "feat: first") {
			t.Fatalf("cli=%v ShowStat header = %q, want the commit message", useCLI, header)
		}
		want := []FileStat{
			{Path: ".gitignore", Added: 1},
			{Path: "a.txt", Added: 3},
			{Path: "dir/b.txt", Added: 1},
			{Path: "gone.txt", Added: 1},
		}
		if !reflect.DeepEqual(stats, want) {
			t.Fatalf("cli=%v ShowStat stats = %+v, want %+v", useCLI, stats, want)
		}
	}
}

// Commit commits the files it names and nothing else that is staged, in
// both backends alike.
func TestCommitTakesOnlyTheFilesItNames(t *testing.T) {
	for _, useCLI := range []bool{true, false} {
		dir := fixture(t)
		cli, gogit := both(dir)
		g := gogit
		if useCLI {
			g = cli
		}
		ctx := context.Background()
		if _, err := g.Commit(ctx, "fix: take b and the new file", "dir/b.txt", "dir/new.txt", "gone.txt"); err != nil {
			t.Fatal(useCLI, err)
		}
		log, err := cli.Log(ctx, "", 1)
		if err != nil || log[0].Subject != "fix: take b and the new file" {
			t.Fatalf("cli=%v log %+v %v", useCLI, log, err)
		}
		status, err := cli.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := []Entry{{X: 'M', Y: ' ', Path: "a.txt"}}
		if !reflect.DeepEqual(status, want) {
			t.Errorf("cli=%v status after commit: %+v", useCLI, status)
		}
	}
}

// A rename staged with git mv is committed whole when both its paths are
// named: the source goes from HEAD as the destination comes in.
func TestCommitTakesAStagedRename(t *testing.T) {
	for _, useCLI := range []bool{true, false} {
		dir := fixture(t)
		cli, gogit := both(dir)
		g := gogit
		if useCLI {
			g = cli
		}
		cmd := exec.Command("git", "mv", "dir/b.txt", "dir/c.txt")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), identity...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git mv: %v %s", err, out)
		}
		ctx := context.Background()
		if _, err := g.Commit(ctx, "refactor: rename b", "dir/b.txt", "dir/c.txt"); err != nil {
			t.Fatal(useCLI, err)
		}
		files, err := cli.Files(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(files, "dir/b.txt") || !slices.Contains(files, "dir/c.txt") {
			t.Errorf("cli=%v files after commit: %v", useCLI, files)
		}
		status, err := cli.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(status, func(e Entry) bool { return e.Path == "dir/b.txt" || e.From == "dir/b.txt" }) {
			t.Errorf("cli=%v status after commit: %+v", useCLI, status)
		}
	}
}

// git before 2.31 rejects --path-format and answers relative to the
// directory it ran in.
func TestCommonDirOnOldGit(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	g := Open(filepath.Join(dir, "sub"), WithExec(func(_ context.Context, _ string, _ []string, _ []byte, args ...string) ([]byte, error) {
		calls++
		if slices.Contains(args, "--path-format=absolute") {
			return nil, os.ErrInvalid
		}
		return []byte("../.git\n"), nil
	}))
	got, err := g.CommonDir(context.Background())
	if err != nil || got != filepath.Join(dir, ".git") || calls != 2 {
		t.Fatalf("CommonDir = %q, %v after %d calls", got, err, calls)
	}
}

// Clone, commit, push and fetch work the same with git and go-git, against a
// remote on disk.
func TestRemoteWorkAsGitDoes(t *testing.T) {
	if !Installed() {
		t.Skip("comparing with git needs git")
	}
	for _, useCLI := range []bool{true, false} {
		// Clone picks its backend too: one clone by git on Windows has CRLF
		// files, which go-git sees as changed.
		backend := "go"
		if useCLI {
			backend = "cli"
		}
		t.Setenv(ModeEnv, backend)
		remote := t.TempDir()
		seed := fixture(t)
		run := func(dir string, args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir, cmd.Env = dir, append(os.Environ(), identity...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		run(remote, "init", "-q", "--bare", "-b", "main")
		run(seed, "push", "-q", remote, "main")
		run(seed, "push", "-q", remote, "main:feature")
		ctx := context.Background()
		dir := filepath.Join(t.TempDir(), "clone")
		var opts []Option
		if useCLI {
			opts = append(opts, WithExec(runGit), WithEnv(append(os.Environ(), identity...)))
		}
		if err := Clone(ctx, remote, dir, "", opts...); err != nil {
			t.Fatal(useCLI, err)
		}
		g := Open(dir, append(opts, WithEnv(append(os.Environ(), identity...)))...)
		g.cli = useCLI
		if head := g.RemoteHead(ctx); head != "origin/main" {
			t.Errorf("cli=%v remote head = %q", useCLI, head)
		}
		if err := g.Checkout(ctx, "feature"); err != nil {
			t.Fatal(useCLI, err)
		}
		if branch, err := g.Branch(ctx); err != nil || branch != "feature" {
			t.Fatalf("cli=%v branch = %q, %v", useCLI, branch, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pushed.txt"), []byte("pushed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := g.AddAll(ctx); err != nil {
			t.Fatal(useCLI, err)
		}
		commit, err := g.CommitStaged(ctx, "feat: push it")
		if err != nil {
			t.Fatal(useCLI, err)
		}
		if files, err := g.CommitFiles(ctx, commit); err != nil || !slices.Equal(files, []string{"pushed.txt"}) {
			t.Errorf("cli=%v commit files = %v, %v", useCLI, files, err)
		}
		if on, err := g.OnRemote(ctx, commit); err != nil || len(on) != 0 {
			t.Errorf("cli=%v an unpushed commit is on %v, %v", useCLI, on, err)
		}
		if err := g.Push(ctx, "origin", "HEAD:refs/heads/feature"); err != nil {
			t.Fatal(useCLI, err)
		}
		if err := g.Fetch(ctx, "origin"); err != nil {
			t.Fatal(useCLI, err)
		}
		if on, err := g.OnRemote(ctx, commit); err != nil || !slices.Contains(on, "origin/feature") {
			t.Errorf("cli=%v a pushed commit is on %v, %v", useCLI, on, err)
		}
		cmd := exec.Command("git", "--git-dir", remote, "log", "-1", "--format=%s", "feature")
		if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "feat: push it" {
			t.Errorf("cli=%v the remote has %q, %v", useCLI, out, err)
		}
	}
	if !ValidBranch("feature/x") || ValidBranch("not a branch..") || ValidBranch("-x") {
		t.Error("ValidBranch")
	}
}

func TestModeChoosesWhereTheGitProgramRuns(t *testing.T) {
	for _, mode := range []struct {
		value        string
		uses, mayUse bool
	}{
		{"", false, Installed()},
		{"cli", true, Installed()},
		{"git", true, Installed()},
		{"go", false, false},
		{"go-git", false, false},
		{" GoGit ", false, false},
	} {
		t.Setenv(ModeEnv, mode.value)
		if got := UsesCLI(); got != mode.uses {
			t.Errorf("%q: UsesCLI = %v, want %v as only cli and git ask for the program", mode.value, got, mode.uses)
		}
		if got := MayUseCLI(); got != mode.mayUse {
			t.Errorf("%q: MayUseCLI = %v, want %v as only a forced go-git forbids an installed git", mode.value, got, mode.mayUse)
		}
	}
}

func TestTreeFilesUsesCommitAndWorkingDirectory(t *testing.T) {
	root := fixture(t)
	for _, mode := range []string{"cli", "go"} {
		t.Setenv(ModeEnv, mode)
		for dir, want := range map[string][]string{root: {".gitignore", "a.txt", "dir/b.txt", "gone.txt"}, filepath.Join(root, "dir"): {"b.txt"}} {
			got, err := Open(dir).TreeFiles(t.Context(), "HEAD")
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s: got %v err=%v want %v", mode, got, err, want)
			}
		}
	}
}

// Work is committed also where Git was never told a name, and a name it does
// know is kept.
func TestCommitWithoutAName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	for _, useCLI := range []bool{true, false} {
		dir := fixture(t)
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "EMAIL=") {
				env = append(env, kv)
			}
		}
		env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.useConfigOnly", "GIT_CONFIG_VALUE_0=true")
		g := Open(dir, WithEnv(env))
		g.cli = useCLI
		if g.Named(t.Context()) {
			t.Fatalf("cli=%v: Git has a name in an empty home", useCLI)
		}
		if _, err := g.Commit(t.Context(), "fix: take b", "dir/b.txt"); err != nil {
			t.Fatal(useCLI, err)
		}
		cli, _ := both(dir)
		if out, err := cli.run(t.Context(), "log", "-1", "--format=%an <%ae>"); err != nil || strings.TrimSpace(string(out)) != "endmin <endmin@localhost>" {
			t.Fatalf("cli=%v: made by %q, %v", useCLI, out, err)
		}
	}
	cli, gogit := both(fixture(t))
	if !cli.Named(t.Context()) || !gogit.Named(t.Context()) {
		t.Fatal("a name in the environment was not seen")
	}
}
