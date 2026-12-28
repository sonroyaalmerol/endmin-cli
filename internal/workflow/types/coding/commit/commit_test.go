package commit

import (
	"slices"
	"strings"
	"testing"
)

func TestCommitEntriesMayBeDirectoriesAndGlobs(t *testing.T) {
	changed := []string{"internal/ui/tui/a.go", "internal/ui/web/b.go", "internal/ui/doc.go", "internal/git/c.go", "internal/git/doc.go", "Taskfile.yml"}
	commits, problem := Place([]Commit{
		{Message: "refactor: nest the ui", Files: []string{"internal/ui/"}},
		{Message: "refactor: the web ui", Files: []string{"internal/ui/web/**"}},
		{Message: "docs: package docs", Files: []string{"internal/*/doc.go", "internal/git/doc.go"}},
		{Message: "refactor: move git", Files: []string{"internal/git", "Taskfile.yml"}},
	}, changed)
	if problem != "" {
		t.Fatal(problem)
	}
	got := map[string][]string{}
	for _, c := range commits {
		got[c.Message] = c.Files
	}
	want := map[string][]string{
		"refactor: nest the ui": {"internal/ui/tui/a.go"},
		"refactor: the web ui":  {"internal/ui/web/b.go"},
		"docs: package docs":    {"internal/ui/doc.go", "internal/git/doc.go"},
		"refactor: move git":    {"internal/git/c.go", "Taskfile.yml"},
	}
	for message, files := range want {
		if !slices.Equal(got[message], files) {
			t.Fatalf("%s = %q, want %q (all %v)", message, got[message], files, got)
		}
	}
	if _, problem := Place([]Commit{{Message: "x", Files: []string{"cmd/", "go.mod"}}}, changed); !strings.Contains(problem, "cmd/, go.mod") || !strings.Contains(problem, changed[0]) {
		t.Fatalf("entries that match nothing: %q, want both named with the files changed", problem)
	}
	if _, problem := Place([]Commit{{Message: "x", Files: []string{"Taskfile.yml"}}, {Message: "y", Files: []string{"Taskfile.yml"}}}, changed); !strings.Contains(problem, "more than one") {
		t.Fatalf("a file named twice: %q", problem)
	}
}
