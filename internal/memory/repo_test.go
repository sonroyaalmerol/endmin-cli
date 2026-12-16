package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func haveGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func runGitCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=endmin",
		"GIT_AUTHOR_EMAIL=endmin@example.com",
		"GIT_COMMITTER_NAME=endmin",
		"GIT_COMMITTER_EMAIL=endmin@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitCommand(t, dir, "init", "-b", "main")
	runGitCommand(t, dir, "commit", "--allow-empty", "-m", "seed")
	return dir
}

func mustResolve(t *testing.T, dir string) RepoIdentity {
	t.Helper()
	identity, err := ResolveRepoID(dir)
	if err != nil {
		t.Fatalf("ResolveRepoID(%q): %v", dir, err)
	}
	return identity
}

// TestResolveRepoIDSharedByWorktreesAndSubdirs is the contract repo memory
// relies on: every path inside one repository, including a linked worktree,
// resolves to one identity.
func TestResolveRepoIDSharedByWorktreesAndSubdirs(t *testing.T) {
	haveGit(t)
	repo := initRepo(t)
	sub := filepath.Join(repo, "internal", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	root := mustResolve(t, repo)
	fromSub := mustResolve(t, sub)
	if !root.IsGit {
		t.Fatalf("identity = %+v, want git", root)
	}
	if root.ID != fromSub.ID {
		t.Fatalf("subdirectory id = %q, want %q", fromSub.ID, root.ID)
	}
	worktree := filepath.Join(t.TempDir(), "wt")
	runGitCommand(t, repo, "worktree", "add", worktree)
	fromWorktree := mustResolve(t, worktree)
	if fromWorktree.ID != root.ID {
		t.Fatalf("worktree id = %q, want %q", fromWorktree.ID, root.ID)
	}
	if fromWorktree.CanonicalRoot != resolveLinks(worktree) {
		t.Fatalf("worktree root = %q, want %q", fromWorktree.CanonicalRoot, worktree)
	}
}

// TestResolveRepoIDSymlinkMatchesTarget proves a symlinked checkout shares its
// memory with the real path instead of forking a second repository identity.
func TestResolveRepoIDSymlinkMatchesTarget(t *testing.T) {
	haveGit(t)
	repo := initRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, want := mustResolve(t, link).ID, mustResolve(t, repo).ID; got != want {
		t.Fatalf("symlink id = %q, want %q", got, want)
	}
}

// TestResolveRepoIDNonGitIsDeterministic covers the fallback identity used by a
// plain directory: same path, same id, and different paths differ.
func TestResolveRepoIDNonGitIsDeterministic(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	a := mustResolve(t, first)
	b := mustResolve(t, first)
	if a.ID != b.ID {
		t.Fatalf("ids differ between calls: %q and %q", a.ID, b.ID)
	}
	if a.IsGit {
		t.Fatalf("identity = %+v, want a directory identity", a)
	}
	if len(a.ID) != RepoIDLen {
		t.Fatalf("id = %q, want %d hex characters", a.ID, RepoIDLen)
	}
	if a.ID == mustResolve(t, second).ID {
		t.Fatal("two directories share one identity")
	}
}

// TestResolveRepoIDRelativeGitFallback exercises the code path used by git older
// than 2.31, which rejects --path-format and prints a path relative to the work
// tree instead of an absolute common directory.
func TestResolveRepoIDRelativeGitFallback(t *testing.T) {
	repo := resolveLinks(t.TempDir())
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	absolute, err := filepath.Abs(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	oldGit := func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "--path-format=absolute" {
			t.Fatalf("old git fallback still used --path-format: %v", args)
		}
		if len(args) == 3 && args[0] == "rev-parse" && args[1] == "--path-format=absolute" {
			return "", os.ErrInvalid
		}
		// A relative common dir, exactly what old git prints from a subdirectory.
		return "../.git\n", nil
	}
	identity, err := resolveRepoID(sub, oldGit)
	if err != nil {
		t.Fatalf("resolveRepoID: %v", err)
	}
	if !identity.IsGit {
		t.Fatalf("identity = %+v, want git", identity)
	}
	if want := identityID("git:" + resolveLinks(absolute)); identity.ID != want {
		t.Fatalf("id = %q, want %q", identity.ID, want)
	}
}

// TestResolveRepoIDAbsoluteGitPreferred proves the modern invocation is tried
// first so the relative fallback only runs on old git.
func TestResolveRepoIDAbsoluteGitPreferred(t *testing.T) {
	common := filepath.Join(t.TempDir(), "common.git")
	calls := 0
	runner := func(_ string, args ...string) (string, error) {
		calls++
		if len(args) == 3 && args[1] == "--path-format=absolute" {
			return common + "\n", nil
		}
		return "", os.ErrInvalid
	}
	identity, err := resolveRepoID(t.TempDir(), runner)
	if err != nil {
		t.Fatalf("resolveRepoID: %v", err)
	}
	if calls != 1 {
		t.Fatalf("git calls = %d, want only the absolute form", calls)
	}
	if want := identityID("git:" + common); identity.ID != want {
		t.Fatalf("id = %q, want %q", identity.ID, want)
	}
}
