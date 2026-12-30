package declared_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/declared"
)

const (
	plain = `document:
  dsl: 2.0.0
  name: triage
  summary: Sort the open issues.
prompt: Sort the issues.
tools: [read_file, code_symbols]
limits:
  refuse: {read_file: "Read nothing here."}
`
	staged = `document:
  dsl: 2.0.0
  name: notes
  summary: Write release notes.
prompt: Write for users.
stages:
  - name: collect
    contract: Collect the changes.
    routes: {advance: write, blocked: recover}
    handoff: {headings: [Changes]}
    tools: [read_file]
  - name: write
    contract: Write the notes.
    routes: {done: end, blocked: recover}
    handoff: {headings: [Notes]}
    tools: [edit_file]
    builds: true
`
)

func write(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func typeOf(t *testing.T, text string) adapter.Type {
	t.Helper()
	m, err := declared.Load(write(t, t.TempDir(), "flow.workflow.yaml", text))
	if err != nil {
		t.Fatal(err)
	}
	return declared.Type(m)
}

func TestTheFirstWorkflowOfANameWinsAndABadOneIsReported(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	write(t, first, "a.workflow.yaml", plain)
	write(t, first, "readme.md", "not a workflow")
	write(t, second, "a.workflow.yaml", strings.Replace(plain, "Sort the open", "Close the open", 1))
	write(t, second, "b.workflow.yaml", staged)
	bad := write(t, second, "c.workflow.yaml", "document: [")
	types, errs := declared.Discover(first, filepath.Join(first, "absent"), second)
	var names []string
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	if !slices.Equal(names, []string{"triage", "notes"}) || types[0].Description != "Sort the open issues." {
		t.Fatalf("types = %v (%q), want triage of the first directory and notes", names, types[0].Description)
	}
	if len(errs) != 1 || !strings.HasPrefix(errs[0].Error(), bad+": ") {
		t.Fatalf("errors = %v, want one for %s", errs, bad)
	}
}

func TestAWorkflowNoSessionCouldRunIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ old, new, want string }{
		"built-in name": {"name: triage", "name: ops", "built-in"},
		"unknown tool":  {"code_symbols", "code_symbol", `unknown tool "code_symbol"`},
		"no tools":      {"tools: [read_file, code_symbols]\n", "", "neither stages nor tools"},
	} {
		text := strings.Replace(plain, tc.old, tc.new, 1)
		if _, err := declared.Load(write(t, t.TempDir(), "flow.workflow.yaml", text)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
}

func TestASessionHasOnlyTheToolsItsWorkflowLists(t *testing.T) {
	typ := typeOf(t, plain)
	known, active := typ.ToolSets(typ.Describe(spec.ModelConfig{}))
	for _, name := range []string{toolloop.ReadFileToolName, "read", "code_symbols", "ask_user", adapter.FinishToolName} {
		if !slices.Contains(known, name) || !slices.Contains(active, name) {
			t.Errorf("%s: known %v, active %v; want both", name, slices.Contains(known, name), slices.Contains(active, name))
		}
	}
	for _, name := range []string{toolloop.EditFileToolName, toolloop.RunProgramToolName, "code_callers"} {
		if !slices.Contains(known, name) || slices.Contains(active, name) {
			t.Errorf("%s: known %v, active %v; want it known, so its calls are refused", name, slices.Contains(known, name), slices.Contains(active, name))
		}
	}
}

func TestAWorkflowWithoutStagesKeepsItsLimitsAndFinishes(t *testing.T) {
	var finished []adapter.Finished
	d, err := typeOf(t, plain).New(adapter.Deps{Finish: func(f adapter.Finished) { finished = append(finished, f) }})
	if err != nil {
		t.Fatal(err)
	}
	if block, _ := d.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: toolloop.ReadFileToolName}); block == nil || block.Reason != "Read nothing here." {
		t.Fatalf("block = %+v, want the manifest's reason", block)
	}
	if _, err := d.Execute(t.Context(), adapter.FinishToolName, "1", json.RawMessage(`{"outcome":"done","report":"Sorted."}`), nil); err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0].Workflow != "triage" || finished[0].Report != "Sorted." {
		t.Fatalf("finished = %+v, want triage with its report", finished)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEachStageOffersItsOwnTools(t *testing.T) {
	typ := typeOf(t, staged)
	for stage, want := range []struct{ offered, not string }{
		{toolloop.ReadFileToolName, toolloop.EditFileToolName},
		{toolloop.EditFileToolName, toolloop.ReadFileToolName},
	} {
		if !typ.Stages.Offers(stage, want.offered) || typ.Stages.Offers(stage, want.not) || !typ.Stages.Offers(stage, engine.ToolHandoff) {
			t.Errorf("stage %d offers %v, want %s and the handoff, not %s", stage, typ.Stages.Tools(stage), want.offered, want.not)
		}
	}
	if len(typ.Entries) != 2 || typ.Entries[0].Name != "collect" {
		t.Fatalf("entries = %+v, want both stages", typ.Entries)
	}
	if text := typ.Prompt.String(); !strings.Contains(text, "Collect → Write") || !strings.HasSuffix(text, "Write for users.") {
		t.Fatalf("prompt = %q, want the stages and then the author's text", text)
	}
}

func TestARunOpensItsFirstStageWithTheTaskAndContract(t *testing.T) {
	host := testkit.NewFakePorts(t.TempDir(), t.TempDir())
	host.SetCurrentModel(&spec.Current{Provider: "test", ID: "model"})
	d, err := typeOf(t, staged).New(adapter.Deps{Host: host, Models: func() spec.ModelConfig { return spec.ModelConfig{} }, Finish: func(adapter.Finished) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := d.Start(t.Context(), adapter.Brief{Task: "Notes for the parser release"}); err != nil {
		t.Fatal(err)
	}
	d.OnSessionStart(t.Context())
	if err := d.RunCommand(t.Context(), engine.CmdBegin, engine.BeginInherit); err != nil {
		t.Fatal(err)
	}
	first := host.Messages[len(host.Messages)-1].Text
	for _, want := range []string{"Notes for the parser release", "Collect the changes."} {
		if !strings.Contains(first, want) {
			t.Errorf("first message lacks %q:\n%s", want, first)
		}
	}
}
