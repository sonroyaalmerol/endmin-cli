package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestRuleBookKeepsFindingsFromTheFirstPassOfARun(t *testing.T) {
	testkit.RequireGit(t)
	repo := testkit.GitRepo(t)
	book := New(execrun.Runner{})
	book.Begin(t.Context(), "run-1", repo)
	source := "package a\n\n// TODO: retry\nvar x = 1\n"
	if err := os.WriteFile(filepath.Join(repo, "undone.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	book.Begin(t.Context(), "run-1", repo)
	found := book.Findings(t.Context(), "run-1")
	if len(found) == 0 || !strings.Contains(codecheck.List(found), "undone.go:3") {
		t.Fatalf("Findings = %v, want the TODO added after the first pass", found)
	}
	if other := book.Findings(t.Context(), "run-2"); len(other) != 0 {
		t.Fatalf("Findings for an untracked run = %v, want none", other)
	}
}

func TestReviewSendsBackTheFirstBrokenReportOnce(t *testing.T) {
	testkit.RequireGit(t)
	repo := testkit.GitRepo(t)
	book := New(execrun.Runner{})
	pass := book.Begin(t.Context(), "run-1", repo)
	if err := os.WriteFile(filepath.Join(repo, "undone.go"), []byte("package a\n\n// TODO: retry\nvar x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	review := Review(t.Context(), pass)
	if err := review(); err == nil || !strings.Contains(err.Error(), "undone.go:3") {
		t.Fatalf("first review = %v, want the broken rule sent back", err)
	}
	if err := review(); err != nil {
		t.Fatalf("second review = %v, want the report let through", err)
	}
	cleanRepo := testkit.GitRepo(t)
	clean := New(execrun.Runner{}).Begin(t.Context(), "run-2", cleanRepo)
	if err := Review(t.Context(), clean)(); err != nil {
		t.Fatalf("a clean pass was sent back: %v", err)
	}
}
