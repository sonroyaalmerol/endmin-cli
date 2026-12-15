package workflow_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	endmintest.Git(t, root, "init", "-q")
	endmintest.Git(t, root, "config", "core.autocrlf", "false")
	write(t, filepath.Join(root, "a.txt"), "alpha\n")
	write(t, filepath.Join(root, "pkg", "b.txt"), "beta\n")
	endmintest.Git(t, root, "add", "-A")
	endmintest.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return root
}

func listing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestWorktreeBaseline(t *testing.T) {
	requireGit(t)
	root := initRepo(t)
	agentDir := t.TempDir()
	before := listing(t, root)
	status := endmintest.Git(t, root, "status", "--porcelain")
	var seen string
	err := workflow.WithBaseline(context.Background(), root, agentDir, nil, func(dir string) error {
		seen = dir
		if dir == root {
			t.Fatal("the baseline must not reuse the working tree")
		}
		data, err := os.ReadFile(filepath.Join(dir, "a.txt"))
		if err != nil {
			return err
		}
		if string(data) != "alpha\n" {
			t.Fatalf("worktree a.txt = %q", data)
		}
		return os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == "" {
		t.Fatal("the callback never ran")
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Fatalf("the worktree must be removed: %v", err)
	}
	if got := endmintest.Git(t, root, "status", "--porcelain"); got != status {
		t.Fatalf("working tree status changed: %q, want %q", got, status)
	}
	if got := listing(t, root); !slices.Equal(got, before) {
		t.Fatalf("working tree listing changed: %v, want %v", got, before)
	}
	if entries, err := os.ReadDir(filepath.Join(agentDir, "workflow-worktrees")); err != nil || len(entries) != 0 {
		t.Fatalf("worktree leftovers: %v %v", entries, err)
	}
}

func TestWorktreeBaselineNeedsGit(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	err := workflow.WithBaseline(context.Background(), root, t.TempDir(), nil, func(string) error {
		t.Fatal("the callback must not run without a repository")
		return nil
	})
	if err == nil {
		t.Fatal("a non-git directory must be refused")
	}
}
