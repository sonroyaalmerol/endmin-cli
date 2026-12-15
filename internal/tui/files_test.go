package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestDefaultFilesWalkFallback(t *testing.T) {
	t.Setenv("PATH", "")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	writeFile(t, filepath.Join(dir, "sub", "b.go"), "b")
	writeFile(t, filepath.Join(dir, ".git", "config"), "c")
	writeFile(t, filepath.Join(dir, "node_modules", "pkg", "index.js"), "d")

	files, err := defaultFiles(context.Background(), dir)
	if err != nil {
		t.Fatalf("defaultFiles: %v", err)
	}
	want := []string{"a.txt", "sub/b.go"}
	if !slices.Equal(files, want) {
		t.Fatalf("defaultFiles = %v, want %v", files, want)
	}
}

func TestDefaultFilesGit(t *testing.T) {
	dir := testkit.GitRepo(t)
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	writeFile(t, filepath.Join(dir, "ignored.txt"), "b")
	writeFile(t, filepath.Join(dir, ".gitignore"), "ignored.txt\n")

	files, err := defaultFiles(context.Background(), dir)
	if err != nil {
		t.Fatalf("defaultFiles: %v", err)
	}
	if !slices.Contains(files, "a.txt") {
		t.Fatalf("defaultFiles = %v, want a.txt", files)
	}
	if slices.Contains(files, "ignored.txt") {
		t.Fatalf("defaultFiles included an ignored file: %v", files)
	}
}

func TestDefaultFilesCancelled(t *testing.T) {
	t.Setenv("PATH", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := defaultFiles(ctx, t.TempDir()); err == nil {
		t.Fatal("expected an error from a cancelled context")
	}
}

func TestDefaultBranch(t *testing.T) {
	dir := testkit.GitRepo(t)
	branch := defaultBranch(dir)
	if branch == "" || branch == "HEAD" {
		t.Fatalf("defaultBranch = %q", branch)
	}
}

func TestDefaultBranchWithoutGit(t *testing.T) {
	t.Setenv("PATH", "")
	if got := defaultBranch(t.TempDir()); got != "" {
		t.Fatalf("defaultBranch = %q, want empty", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}
