package memory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func mustResolve(t *testing.T, dir string) RepoIdentity {
	t.Helper()
	identity, err := ResolveRepoID(t.Context(), dir)
	if err != nil {
		t.Fatalf("ResolveRepoID(t.Context(), %q): %v", dir, err)
	}
	return identity
}

func TestResolveRepoIDSharedByWorktreesAndSubdirs(t *testing.T) {
	repo := testkit.GitRepo(t)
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
	testkit.RequireGit(t)
	testkit.Git(t, repo, "worktree", "add", worktree)
	fromWorktree := mustResolve(t, worktree)
	if fromWorktree.ID != root.ID {
		t.Fatalf("worktree id = %q, want %q", fromWorktree.ID, root.ID)
	}
	if fromWorktree.CanonicalRoot != resolveLinks(worktree) {
		t.Fatalf("worktree root = %q, want %q", fromWorktree.CanonicalRoot, worktree)
	}
}

func TestResolveRepoIDSymlinkMatchesTarget(t *testing.T) {
	repo := testkit.GitRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, want := mustResolve(t, link).ID, mustResolve(t, repo).ID; got != want {
		t.Fatalf("symlink id = %q, want %q", got, want)
	}
}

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
