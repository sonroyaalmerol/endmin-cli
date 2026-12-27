package fastbreaker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

func TestScopeAndSetbacksWarnAndTripAtTheirLimits(t *testing.T) {
	for _, c := range []struct {
		scope  Scope
		level  workflow.FastLevel
		reason string
	}{
		{Scope{ChangedFiles: 5, AffectedPackages: 3, AffectedCallers: 19, WorkerFailures: 1, ReviewFindings: 1}, workflow.FastNone, ""},
		{Scope{ChangedFiles: 6}, workflow.FastYellow, "changed files: 6, at the yellow limit of 6"},
		{Scope{ChangedFiles: 11}, workflow.FastYellow, "changed files: 11, at the yellow limit of 6"},
		{Scope{ChangedFiles: 12}, workflow.FastRed, "changed files: 12, at the red limit of 12"},
		{Scope{AffectedPackages: 4}, workflow.FastYellow, "affected packages: 4, at the yellow limit of 4"},
		{Scope{AffectedPackages: 8}, workflow.FastRed, "affected packages: 8, at the red limit of 8"},
		{Scope{AffectedCallers: 20}, workflow.FastYellow, "affected callers: 20, at the yellow limit of 20"},
		{Scope{AffectedCallers: 50}, workflow.FastRed, "affected callers: 50, at the red limit of 50"},
		{Scope{FailedChecks: 1}, workflow.FastYellow, "new check failures: 1, at the yellow limit of 1"},
		{Scope{FailedChecks: 3}, workflow.FastRed, "new check failures: 3, at the red limit of 3"},
		{Scope{WorkerFailures: 2}, workflow.FastYellow, "failed worker passes: 2, at the yellow limit of 2"},
		{Scope{WorkerFailures: 3}, workflow.FastRed, "failed worker passes: 3, at the red limit of 3"},
		{Scope{ReviewFindings: 2}, workflow.FastYellow, "reviews with findings: 2, at the yellow limit of 2"},
		{Scope{ReviewFindings: 3}, workflow.FastRed, "reviews with findings: 3, at the red limit of 3"},
	} {
		level, reason := pressure(workflow.State{}, spec.FastBreaker{}, c.scope)
		if level != c.level || reason != c.reason {
			t.Errorf("pressure(%+v) = %v %q, want %v %q", c.scope, level, reason, c.level, c.reason)
		}
	}
}

func scopeOfALibraryChange(t *testing.T, built bool) Scope {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":     "module example.com/m\n\ngo 1.24\n",
		"lib/lib.go": "package lib\n\nfunc Value() int { return 1 }\n",
		"app/app.go": "package app\n\nimport \"example.com/m/lib\"\n\nfunc Use() int { return lib.Value() }\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if built {
		if _, err := codegraph.Build(t.Context(), root, codegraph.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	store, err := workflow.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	b := New(Config{
		Store:        store,
		Cwd:          func() string { return root },
		GraphOptions: func() codegraph.Options { return codegraph.Options{} },
		FailedChecks: func(string) int { return 0 },
		Findings:     func(workflow.State) int { return 0 },
	})
	return b.observe("run", workflow.State{FastTouched: []string{"lib/lib.go"}})
}

func TestABuiltCodeGraphCountsTheCallersOfAChange(t *testing.T) {
	want := Scope{ChangedFiles: 1, AffectedPackages: 2, AffectedCallers: 1}
	if got := scopeOfALibraryChange(t, true); got != want {
		t.Fatalf("scope = %+v, want %+v: app calls the changed function", got, want)
	}
}

func TestWithoutACodeGraphTheScopeIsTheChangedDirectories(t *testing.T) {
	want := Scope{ChangedFiles: 1, AffectedPackages: 1}
	if got := scopeOfALibraryChange(t, false); got != want {
		t.Fatalf("scope = %+v, want %+v: nothing may build a graph to answer", got, want)
	}
}
