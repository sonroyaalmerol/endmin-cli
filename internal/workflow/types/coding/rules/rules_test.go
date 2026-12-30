package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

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
	must.OK(t, os.WriteFile(filepath.Join(repo, "undone.go"), []byte(source), 0o600))
	book.Begin(t.Context(), "run-1", repo)
	found := book.Findings(t.Context(), "run-1")
	if len(found) == 0 || !strings.Contains(codecheck.List(found), "undone.go:3") {
		t.Fatalf("Findings = %v, want the TODO added after the first pass", found)
	}
	if other := book.Findings(t.Context(), "run-2"); len(other) != 0 {
		t.Fatalf("Findings for an untracked run = %v, want none", other)
	}
}

func reviewPass(t *testing.T, files ...string) (*codecheck.Tracker, func(string) error) {
	t.Helper()
	testkit.RequireGit(t)
	repo := testkit.GitRepo(t)
	pass := New(execrun.Runner{}).Begin(t.Context(), "run-1", repo)
	for _, name := range files {
		must.OK(t, os.WriteFile(filepath.Join(repo, name), []byte("package a\n\n// TODO: retry\nvar x = 1\n"), 0o600))
	}
	return pass, Review(t.Context(), pass)
}

func TestReviewSendsBackTheFirstBrokenReportOnce(t *testing.T) {
	_, review := reviewPass(t, "undone.go")
	err := review("")
	if err == nil {
		t.Fatal("first review = nil, want the broken rule sent back")
	}
	text := err.Error()
	if !strings.Contains(text, "undone.go:3") {
		t.Fatalf("first review = %v, want the broken rule sent back", err)
	}
	if err := review(""); err != nil {
		t.Fatalf("second review = %v, want the report let through", err)
	}
	cleanRepo := testkit.GitRepo(t)
	clean := New(execrun.Runner{}).Begin(t.Context(), "run-2", cleanRepo)
	if err := Review(t.Context(), clean)(""); err != nil {
		t.Fatalf("a clean pass was sent back: %v", err)
	}
}

func TestReviewAcceptsAReportThatExplainsEachFindingByPathAndRule(t *testing.T) {
	pass, review := reviewPass(t, "undone.go")
	if err := review("undone.go:3 Placeholder kept as a reminder for the next pass"); err != nil {
		t.Fatalf("review = %v, want the report that explains the finding let through", err)
	}
	if found := pass.Findings(t.Context()); len(found) == 0 {
		t.Fatal("Findings after an accepted report is empty, want the open finding still forwarded to the reviewer")
	}
}

func TestReviewSendsBackAReportThatNamesOnlyThePath(t *testing.T) {
	_, review := reviewPass(t, "undone.go")
	err := review("undone.go:3 says something")
	if err == nil {
		t.Fatal("review = nil, want the report naming only the path sent back")
	}
	text := err.Error()
	if !strings.Contains(text, "undone.go:3") {
		t.Fatalf("review = %v, want the report naming only the path sent back", err)
	}
}

func TestReviewSendsBackAReportThatNamesThePathAndRuleOnSeparateLines(t *testing.T) {
	_, review := reviewPass(t, "undone.go")
	err := review("undone.go:3\nplaceholder kept on purpose")
	if err == nil {
		t.Fatal("review = nil, want the report naming path and rule apart sent back")
	}
	text := err.Error()
	if !strings.Contains(text, "undone.go:3") {
		t.Fatalf("review = %v, want the report naming path and rule apart sent back", err)
	}
}

func TestReviewSendsBackOnlyTheUnexplainedFinding(t *testing.T) {
	_, review := reviewPass(t, "undone.go", "other.go")
	err := review("undone.go placeholder kept on purpose")
	if err == nil {
		t.Fatal("review = nil, want the unexplained finding sent back")
	}
	text := err.Error()
	if !strings.Contains(text, "other.go:3") {
		t.Fatalf("review = %v, want the unexplained finding sent back", err)
	}
	if strings.Contains(text, "undone.go") {
		t.Fatalf("review = %v, want only the unexplained finding listed", err)
	}
}
