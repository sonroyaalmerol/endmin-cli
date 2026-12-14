package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

type wtRunner struct {
	result Result
	err    error
}

func (r wtRunner) Run(context.Context, string, []string, RunOpts, func(string)) (Result, error) {
	return r.result, r.err
}

func wtGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func wtWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wtWalk(t *testing.T, root string) []string {
	t.Helper()
	var rels []string
	if err := walkSources(context.Background(), root, func(rel string) error {
		rels = append(rels, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(rels)
	return rels
}

func TestDiscoveryRootFallsBackWithoutGit(t *testing.T) {
	root := t.TempDir()
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryRoot(context.Background(), wtRunner{result: Result{Code: 128, Stderr: "fatal: not a git repository"}}, root); got != abs {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), wtRunner{err: errors.New("git missing")}, root); got != abs {
		t.Fatalf("discoveryRoot after runner error = %q, want %q", got, abs)
	}
	if got := discoveryRoot(context.Background(), nil, root); got != abs {
		t.Fatalf("discoveryRoot without a runner = %q, want %q", got, abs)
	}
}

func TestDiscoveryRootUsesGitTopLevel(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryRoot(context.Background(), ExecRunner{}, sub); pathguard.ResolveLenient(got) != pathguard.ResolveLenient(abs) {
		t.Fatalf("discoveryRoot = %q, want %q", got, abs)
	}
}

func TestWalkSourcesNonGit(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "main.go", "package main\n")
	wtWrite(t, root, "sub/util.go", "package sub\n")
	wtWrite(t, root, "notes.txt", "not source\n")
	wtWrite(t, root, "node_modules/x.js", "module.exports = 1\n")
	wtWrite(t, root, "vendor/y.go", "package y\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, ".git/config", "[core]\n")
	wtWrite(t, root, "secrets/key.go", "package secrets\n")
	wtWrite(t, root, ".gitignore", "ignored.go\n")
	wtWrite(t, root, "ignored.go", "package ignored\n")
	if got, want := wtWalk(t, root), []string{"main.go", "sub/util.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
}

func TestWalkSourcesNoCommits(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	wtWrite(t, root, "pending.go", "package pending\n")
	if got, want := wtWalk(t, root), []string{"pending.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
}

func TestWalkSourcesSeesUncommittedFiles(t *testing.T) {
	root := t.TempDir()
	wtGit(t, root, "init", "-q")
	wtWrite(t, root, "tracked.go", "package tracked\n")
	wtGit(t, root, "add", "-A")
	wtGit(t, root, "commit", "-q", "-m", "init")
	wtWrite(t, root, "tracked.go", "package tracked\n\nfunc Changed() {}\n")
	wtWrite(t, root, "fresh.go", "package fresh\n")
	if got, want := wtWalk(t, root), []string{"fresh.go", "tracked.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
}

func TestWalkSourcesSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	wtWrite(t, outside, "leak.go", "package leak\n")
	wtWrite(t, root, "real.go", "package real\n")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "leak.go"), filepath.Join(root, "linked.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, want := wtWalk(t, root), []string{"real.go"}; !slices.Equal(got, want) {
		t.Fatalf("walkSources = %v, want %v", got, want)
	}
	if _, err := readSource(root, "linked.go"); err == nil {
		t.Fatal("readSource must not follow a symlink outside the root")
	}
	if _, err := readSource(root, filepath.Join("linked", "leak.go")); err == nil {
		t.Fatal("readSource must not follow a symlinked directory outside the root")
	}
}

func TestReadSourceRejectsBinaryAndOversize(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, "text.go", "package text\n")
	wtWrite(t, root, "binary.go", "package x\x00\n")
	wtWrite(t, root, "big.go", strings.Repeat("x", sourceReadLimit+1))
	if data, err := readSource(root, "text.go"); err != nil || string(data) != "package text\n" {
		t.Fatalf("readSource = %q (%v)", data, err)
	}
	if _, err := readSource(root, "binary.go"); err == nil {
		t.Fatal("binary data must be rejected")
	}
	if _, err := readSource(root, "big.go"); err == nil {
		t.Fatal("oversize data must be rejected")
	}
	if _, err := readSource(root, "missing.go"); err == nil {
		t.Fatal("a missing file must be rejected")
	}
}

func TestScoutRejectsHiddenAndIgnoredPaths(t *testing.T) {
	root := t.TempDir()
	wtWrite(t, root, ".git/config", "[core]\n")
	wtWrite(t, root, "node_modules/x.js", "module.exports = 1\n")
	wtWrite(t, root, ".env", "SECRET=1\n")
	wtWrite(t, root, "visible.go", "package visible\n")
	ctx := context.Background()
	if _, err := ScoutRead(ctx, root, ".git/config", 1, 1); err == nil || err.Error() != ErrScoutReadPath {
		t.Fatalf("ScoutRead(.git/config) = %v", err)
	}
	for _, path := range []string{".git/config", "node_modules/x.js", ".env"} {
		if _, err := ScoutSearch(ctx, root, "SECRET", filepath.Dir(path)); err == nil || err.Error() != ErrScoutScope {
			t.Fatalf("ScoutSearch(%q) = %v", path, err)
		}
	}
	files, err := ScoutFiles(ctx, root, "")
	if err != nil || files != "visible.go" {
		t.Fatalf("ScoutFiles = %q (%v)", files, err)
	}
}
