package coding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// striker strikes out the files it is told of.
type striker struct{ byProducts, planned []string }

func (s striker) ByProducts(_ context.Context, _ string, files []string) ([]bool, error) {
	return marks(files, s.byProducts), nil
}

func (s striker) Planned(_ context.Context, _ string, files []string) ([]bool, error) {
	return marks(files, s.planned), nil
}

func marks(files, struck []string) []bool {
	out := make([]bool, len(files))
	for i, file := range files {
		out[i] = slices.ContainsFunc(struck, func(s string) bool { return strings.HasSuffix(file, s) })
	}
	return out
}

// inExecute is an engine with a run in Execute, in a repository that has
// committed internal/cache.go.
func inExecute(t *testing.T, strike Striker) (*Engine, spec.Marker) {
	t.Helper()
	agent, cwd := t.TempDir(), t.TempDir()
	testkit.RequireGit(t)
	testkit.Git(t, cwd, "init", "-q")
	writeIn(t, cwd, "internal/cache.go", "package internal\n")
	testkit.Git(t, cwd, "add", ".")
	testkit.Git(t, cwd, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "first")
	host := testkit.NewFakePorts(agent, cwd)
	e := New(host, execrun.Runner{}, nil, Config{AgentDir: agent, Strike: strike})
	closeAtCleanup(t, e)
	id, _, err := e.store.CreateRun(workflow.CreateRunOpts{Cwd: host.Cwd(), Task: "speed it up"})
	must.OK(t, err)
	must.OK(t, e.store.SaveState(id, workflow.State{Stage: workflow.StageExecute, SessionID: host.SessionID()}))
	marker := spec.Marker{ID: id, Stage: workflow.StageExecute}
	raw, err := json.Marshal(marker)
	must.OK(t, err)
	host.AppendEntry(workflow.MarkerType, json.RawMessage(raw))
	must.OK(t, e.store.WriteFile(e.store.ArtifactPath(id, workflow.StagePlan), []byte("## Steps\n1. Make internal/cache.go O(1).\n"), 0o600))
	return e, marker
}

// What the model of Execute changes goes back, whatever command it used;
// what running a check left behind stays when the classifier says so.
func TestTheModelOfExecuteChangesNothingItself(t *testing.T) {
	e, _ := inExecute(t, striker{byProducts: []string{"cover.out"}})
	code, cover := filepath.Join(e.host.Cwd(), "cache.go"), filepath.Join(e.host.Cwd(), "cover.out")
	back, note := e.Changed(t.Context(), adapter.ToolCallEvent{ToolName: "run_program", Input: map[string]any{"argv": []string{"sh", "./cover.sh"}}}, []string{code, cover})
	if !slices.Equal(back, []string{code}) || !strings.Contains(note, "cache.go") || !strings.Contains(note, "implement_worker") {
		t.Fatalf("back %q, %q", back, note)
	}
	if back, _ := e.Changed(t.Context(), adapter.ToolCallEvent{ToolName: "glossary", Input: map[string]any{"action": "rename"}}, []string{code}); back != nil {
		t.Fatalf("a rename in Execute went back: %q", back)
	}
	// Without a classifier, all the rule found goes back.
	e.cfg.Strike = nil
	if back, _ := e.Changed(t.Context(), adapter.ToolCallEvent{ToolName: "run_program"}, []string{code, cover}); len(back) != 2 {
		t.Fatalf("back %q", back)
	}
}

// What the implementer changes beyond the plan is said, and Execute cannot
// hand off without explaining it.
func TestChangesOutsideThePlanAreExplained(t *testing.T) {
	e, marker := inExecute(t, striker{planned: []string{"cache_test.go"}})
	must.OK(t, e.recordBaseline(t.Context(), marker.ID))
	cwd := e.host.Cwd()
	writeIn(t, cwd, "internal/cache.go", "package internal\n\nvar x = 1\n")
	writeIn(t, cwd, "internal/cache_test.go", "package internal\n")
	writeIn(t, cwd, "internal/other.go", "package internal\n")
	note := e.checkPlanned(t.Context(), marker.ID)
	if !strings.Contains(note, "internal/other.go") || strings.Contains(note, "cache_test.go") || strings.Contains(note, "cache.go,") {
		t.Fatalf("note = %q", note)
	}
	must.Equal(t, e.checkPlanned(t.Context(), marker.ID), "")
	must.Contain(t, e.unexplained(marker, workflow.OutcomeDone, "## Changes\nx\n## Deviations\nNone.\n"), "internal/other.go")
	if problem := e.unexplained(marker, workflow.OutcomeDone, "## Deviations\n- internal/other.go: the cache needed a helper.\n## Remaining risks\nnone\n"); problem != "" {
		t.Fatal(problem)
	}
	must.Equal(t, e.unexplained(marker, workflow.OutcomeDone, "## Deviations\n- `internal/`: helpers the cache needed.\n"), "")
	if problem := e.unexplained(marker, workflow.OutcomeDone, "## Deviations\n- internal/cache.go grew a helper.\n"); problem == "" {
		t.Fatal("a file in the same directory explained another")
	}
	must.Equal(t, e.unexplained(marker, workflow.OutcomeBlocked, ""), "")
	if problem := e.unexplained(spec.Marker{ID: marker.ID, Stage: workflow.StagePlan}, workflow.OutcomeDone, ""); problem != "" {
		t.Fatal("another stage is held to Execute's rule")
	}
}

// A tool the table does not name may only come from an agent's own tools,
// and works only in Execute; a run never starts another.
func TestTheTableNamesEveryToolOfTheWorkflow(t *testing.T) {
	all, _ := ToolSets(Describe(testkit.TestPrefs()))
	for _, tool := range all {
		if !stageAccess.Named(tool) {
			t.Errorf("%s has no rule", tool)
		}
	}
	for stage := range workflow.Stages {
		if slices.Contains(StageTools(stage), "workflow_start") {
			t.Errorf("stage %d offers to start a run", stage)
		}
	}
}

// Files that differed from the last commit before the implementer first ran
// are not its changes, unless it changed them again.
func TestChangesFromBeforeTheRunAreNotTheImplementers(t *testing.T) {
	e, marker := inExecute(t, striker{})
	dir := filepath.Join(e.host.Cwd(), "internal")
	must.OK(t, os.MkdirAll(dir, 0o755))
	for _, name := range []string{"stale.go", "touched.go"} {
		must.OK(t, os.WriteFile(filepath.Join(dir, name), []byte("package internal\n"), 0o600))
	}
	must.OK(t, e.recordBaseline(t.Context(), marker.ID))
	must.OK(t, os.WriteFile(filepath.Join(dir, "touched.go"), []byte("package internal\n\nvar x = 1\n"), 0o600))
	must.OK(t, e.recordBaseline(t.Context(), marker.ID))
	note := e.checkPlanned(t.Context(), marker.ID)
	if !strings.Contains(note, "internal/touched.go") || strings.Contains(note, "stale.go") {
		t.Fatalf("note = %q", note)
	}
}

func writeIn(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	must.OK(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must.OK(t, os.WriteFile(path, []byte(text), 0o600))
}
