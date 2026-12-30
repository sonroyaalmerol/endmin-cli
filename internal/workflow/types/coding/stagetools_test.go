package coding_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestEveryStageToolIsKnown pins that each tool a stage activates is in the
// host's known set. Activation silently drops a name the host does not know,
// so a stage prompt that names it would send the model to a tool it cannot
// call.
func TestEveryStageToolIsKnown(t *testing.T) {
	known, _ := coding.ToolSets(newEnv(t).engine.Describe())
	for stage := 0; stage <= 3; stage++ {
		for _, name := range coding.StageTools(stage) {
			if !slices.Contains(known, name) {
				t.Errorf("stage %d activates %q, which the host does not know, so it is dropped", stage, name)
			}
		}
	}
}

func TestAListOfEditsIsAllowedInExecuteOnlyWhenEveryPathIsInTheRun(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	list := func(paths ...string) adapter.ToolCallEvent {
		edits := make([]any, len(paths))
		for i, path := range paths {
			edits[i] = map[string]any{"path": path}
		}
		return adapter.ToolCallEvent{ToolName: toolloop.EditFileToolName, Input: map[string]any{"edits": edits}}
	}
	notes := filepath.Join(e.store.RunDir(id), "task.md")
	if blk, _ := e.engine.OnToolCall(e.ctx, list(notes, notes)); blk != nil {
		t.Errorf("edits of the run's notes = %+v, want allowed", blk)
	}
	for _, other := range []string{filepath.Join(e.project, "retry.go"), ""} {
		if blk, _ := e.engine.OnToolCall(e.ctx, list(notes, other)); blk == nil || !strings.HasPrefix(blk.Reason, workflow.ErrExecuteDirectWrite) {
			t.Errorf("edits of the notes and %q = %+v, want refusal %q", other, blk, workflow.ErrExecuteDirectWrite)
		}
	}
}

func TestAListOfEditsThatReachesAWorkflowFileIsRefused(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	edits := []any{map[string]any{"path": filepath.Join(e.project, "retry.go")}, map[string]any{"path": filepath.Join(e.store.RunDir(id), "task.md")}}
	blk, _ := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: "edit", Input: map[string]any{"edits": edits}})
	if blk == nil || blk.Reason != workflow.ErrNativeVirtual {
		t.Errorf("edit = %+v, want %q, as the second path is a run file", blk, workflow.ErrNativeVirtual)
	}
}

func TestTheToolsEachStageOffers(t *testing.T) {
	always := []string{toolloop.RunScriptToolName, toolloop.WaitUntilToolName}
	for _, tool := range memorytool.Specs() {
		always = append(always, tool.Name)
	}
	for _, stage := range []int{workflow.StageResearch, workflow.StagePlan, workflow.StageExecute} {
		tools := coding.StageTools(stage)
		for _, name := range always {
			if !slices.Contains(tools, name) {
				t.Errorf("stage %d offers %v, want %s", stage, tools, name)
			}
		}
		if slices.Contains(tools, toolloop.EditFileToolName) != (stage == workflow.StageExecute) {
			t.Errorf("stage %d offers %v; %s belongs to Execute alone", stage, tools, toolloop.EditFileToolName)
		}
	}
}

func TestWhatWritesWaitsForExecute(t *testing.T) {
	const early, inside = "run_script with write=true is only allowed in the Execute stage", workflow.ErrExecuteDirectWrite
	e := newEnv(t)
	run := e.store.RunDir(e.startResearch(startPrompt))
	notes := filepath.Join(run, "task.md")
	edit := func(path string) map[string]any { return map[string]any{"path": path, "old": "x", "new": "y"} }
	for _, stage := range []int{workflow.StageResearch, workflow.StagePlan, workflow.StageExecute} {
		if stage != workflow.StageResearch {
			e.advanceTo(stage)
		}
		for _, tc := range []struct {
			tool            string
			input           map[string]any
			before, execute string
		}{
			{toolloop.RunScriptToolName, map[string]any{"code": "package main"}, "", ""},
			{toolloop.RunScriptToolName, map[string]any{"code": "package main", "write": false}, "", ""},
			{toolloop.RunScriptToolName, map[string]any{"code": "package main", "write": true}, early, ""},
			{toolloop.EditFileToolName, edit(notes), workflow.ErrPreExecuteToolBlocked, ""},
			{toolloop.EditFileToolName, edit(run), workflow.ErrPreExecuteToolBlocked, inside},
			{toolloop.EditFileToolName, edit(filepath.Join(run+"-other", "task.md")), workflow.ErrPreExecuteToolBlocked, inside},
			{toolloop.EditFileToolName, edit(filepath.Join(e.project, "retry.go")), workflow.ErrPreExecuteToolBlocked, inside},
		} {
			want := tc.before
			if stage == workflow.StageExecute {
				want = tc.execute
			}
			blk, mutated := e.engine.OnToolCall(e.ctx, adapter.ToolCallEvent{ToolName: tc.tool, Input: tc.input})
			if mutated != nil || (blk != nil) != (want != "") || blk != nil && (!blk.Block || !strings.Contains(blk.Reason, want)) {
				t.Errorf("stage %d: %s %v = %+v %v, want refusal %q", stage, tc.tool, tc.input, blk, mutated, want)
			}
		}
	}
}
