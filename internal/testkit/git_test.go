package testkit_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func headCommit(t *testing.T, dir string) *object.Commit {
	t.Helper()
	repo := testkit.GitOpen(t, dir)
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("expected a commit at HEAD of %s: %v", dir, err)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func committedFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := headCommit(t, dir).Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := files.ForEach(func(f *object.File) error {
		names = append(names, f.Name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestGitCommitTrackedLeavesUntrackedFilesOut(t *testing.T) {
	dir := t.TempDir()
	testkit.GitInitEmpty(t, dir)
	writeFile(t, dir, "tracked.txt", "one\n")
	testkit.GitCommitAll(t, dir, "add")
	writeFile(t, dir, "tracked.txt", "two\n")
	writeFile(t, dir, "untracked.txt", "new\n")

	testkit.GitCommitTracked(t, dir, "change")

	if got, want := committedFiles(t, dir), []string{"tracked.txt"}; !slices.Equal(got, want) {
		t.Errorf("committed files = %v, want %v because untracked files stay out", got, want)
	}
	file, err := headCommit(t, dir).File("tracked.txt")
	if err != nil {
		t.Fatal(err)
	}
	content, err := file.Contents()
	if err != nil {
		t.Fatal(err)
	}
	if content != "two\n" {
		t.Errorf("tracked.txt at HEAD = %q, want the changed content", content)
	}
}
