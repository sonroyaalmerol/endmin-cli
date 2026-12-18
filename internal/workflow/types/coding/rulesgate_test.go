package coding

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestUndoneWorkMustBeNamedInDeviations(t *testing.T) {
	testkit.RequireGit(t)
	repo := testkit.GitRepo(t)
	deps := Deps{Runner: execrun.Runner{}, rules: newRuleBook(execrun.Runner{})}
	e := &Engine{impl: &ImplementWorker{deps: deps}}
	marker := spec.Marker{ID: "run-1"}
	if got := e.rulesGate(t.Context(), marker, ""); got != nil {
		t.Fatalf("a run without a pass is held back: %v", got)
	}
	if pass := deps.rules.begin(t.Context(), marker.ID, repo); pass == nil {
		t.Fatal("the project is not tracked")
	}
	source := "package a\n\n// TODO: retry\nvar x = 1\n"
	if err := os.WriteFile(filepath.Join(repo, "undone.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	// A later pass must not hide what an earlier one left.
	deps.rules.begin(t.Context(), marker.ID, repo)
	got := e.rulesGate(t.Context(), marker, "## Changes\nundone.go\n\n## Deviations\nnone\n")
	if len(got) != 1 || !strings.Contains(got[0].Detail, "undone.go:3") {
		t.Fatalf("violations = %v, want the TODO in undone.go", got)
	}
	if got := e.rulesGate(t.Context(), marker, "## Deviations\nundone.go keeps a TODO: the API is not released yet.\n"); got != nil {
		t.Fatalf("an explained TODO is held back: %v", got)
	}
}

func TestTheUsersWordsMustStayOutOfTheProject(t *testing.T) {
	testkit.RequireGit(t)
	repo := testkit.GitRepo(t)
	deps := Deps{Runner: execrun.Runner{}, rules: newRuleBook(execrun.Runner{})}
	e := &Engine{impl: &ImplementWorker{deps: deps}}
	marker := spec.Marker{ID: "run-1"}
	deps.rules.begin(t.Context(), marker.ID, repo, "Add retries to the loader, and from now on always prefer small pure functions over methods.")
	note := "# Style\n\nFrom now on always prefer small pure functions over methods.\n"
	if err := os.WriteFile(filepath.Join(repo, "STYLE.md"), []byte(note), 0o600); err != nil {
		t.Fatal(err)
	}
	got := e.rulesGate(t.Context(), marker, "## Deviations\nnone\n")
	if len(got) != 1 || !strings.Contains(got[0].Detail, "STYLE.md:1 user instruction") {
		t.Fatalf("violations = %v, want the user's words in STYLE.md", got)
	}
}
