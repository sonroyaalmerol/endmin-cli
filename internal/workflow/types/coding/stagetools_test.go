package coding_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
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

func TestRunScriptIsOfferedInEveryStage(t *testing.T) {
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		if !slices.Contains(coding.StageTools(stage), toolloop.RunScriptToolName) {
			t.Errorf("stage %d offers %v, want %s", stage, coding.StageTools(stage), toolloop.RunScriptToolName)
		}
	}
}

func TestWaitUntilIsOfferedInEveryStage(t *testing.T) {
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		if !slices.Contains(coding.StageTools(stage), toolloop.WaitUntilToolName) {
			t.Errorf("stage %d offers %v, want %s", stage, coding.StageTools(stage), toolloop.WaitUntilToolName)
		}
	}
}

func editFileCall(t *testing.T, path string) adapter.ToolCallEvent {
	t.Helper()
	data, err := json.Marshal(struct {
		Path string `json:"path"`
		Old  string `json:"old"`
		New  string `json:"new"`
	}{Path: path, Old: "x", New: "y"})
	if err != nil {
		t.Fatal(err)
	}
	event := adapter.ToolCallEvent{ToolName: toolloop.EditFileToolName}
	if err := base.Unmarshal(data, &event.Input); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestEditFileIsOfferedOnlyInExecute(t *testing.T) {
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan} {
		if slices.Contains(coding.StageTools(stage), toolloop.EditFileToolName) {
			t.Fatalf("stage %d offers %v, must not offer %s before Execute", stage, coding.StageTools(stage), toolloop.EditFileToolName)
		}
	}
	if !slices.Contains(coding.StageTools(workflow.StageExecute), toolloop.EditFileToolName) {
		t.Fatalf("Execute offers %v, want %s", coding.StageTools(workflow.StageExecute), toolloop.EditFileToolName)
	}
}

func expectEditFileBlocked(t *testing.T, e *env, path string) {
	t.Helper()
	blk, mutated := e.engine.OnToolCall(e.ctx, editFileCall(t, path))
	if blk == nil || !blk.Block || !strings.Contains(blk.Reason, workflow.ErrPreExecuteToolBlocked) || mutated != nil {
		t.Fatalf("edit_file %q before Execute = %+v %v, want refusal containing %q", path, blk, mutated, workflow.ErrPreExecuteToolBlocked)
	}
}

func TestEditFileIsBlockedBeforeExecute(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	path := filepath.Join(e.store.RunDir(id), "task.md")
	expectEditFileBlocked(t, e, path)
	e.advanceTo(workflow.StageDesign)
	expectEditFileBlocked(t, e, path)
	e.advanceTo(workflow.StagePlan)
	expectEditFileBlocked(t, e, path)
}

func TestEditFileIsAllowedInExecute(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	path := filepath.Join(e.store.RunDir(id), "task.md")
	blk, mutated := e.engine.OnToolCall(e.ctx, editFileCall(t, path))
	if blk != nil || mutated != nil {
		t.Fatalf("edit_file %q in Execute = %+v %v, want allowed", path, blk, mutated)
	}
}

func TestEditFileIsRefusedForRunDirAndSiblingPrefixInExecute(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	for _, path := range []string{e.store.RunDir(id), e.store.RunDir(id) + "-other" + string(filepath.Separator) + "task.md"} {
		blk, mutated := e.engine.OnToolCall(e.ctx, editFileCall(t, path))
		if blk == nil || !blk.Block || !strings.HasPrefix(blk.Reason, workflow.ErrExecuteDirectWrite) || mutated != nil {
			t.Errorf("edit_file %q in Execute = %+v %v, want refusal %q", path, blk, mutated, workflow.ErrExecuteDirectWrite)
		}
	}
}

func TestEditFileIsRefusedForRepositoryPathsInExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	blk, mutated := e.engine.OnToolCall(e.ctx, editFileCall(t, filepath.Join(e.project, "retry.go")))
	if blk == nil || !blk.Block || !strings.HasPrefix(blk.Reason, workflow.ErrExecuteDirectWrite) || mutated != nil {
		t.Fatalf("edit_file on a repository path in Execute = %+v %v, want refusal %q", blk, mutated, workflow.ErrExecuteDirectWrite)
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

func runScriptCall(t *testing.T, input string) adapter.ToolCallEvent {
	t.Helper()
	event := adapter.ToolCallEvent{ToolName: toolloop.RunScriptToolName}
	if err := base.Unmarshal([]byte(input), &event.Input); err != nil {
		t.Fatal(err)
	}
	return event
}

func expectRunScriptReadOnlyAllowed(t *testing.T, e *env) {
	t.Helper()
	call := runScriptCall(t, `{"code":"package main"}`)
	blk, mutated := e.engine.OnToolCall(e.ctx, call)
	if blk != nil || mutated != nil {
		t.Errorf("run_script with write omitted = %+v %v, want allowed before Execute", blk, mutated)
	}
	call = runScriptCall(t, `{"code":"package main","write":false}`)
	blk, mutated = e.engine.OnToolCall(e.ctx, call)
	if blk != nil || mutated != nil {
		t.Errorf("run_script with write=false = %+v %v, want allowed before Execute", blk, mutated)
	}
}

func TestRunScriptReadOnlyIsAllowedBeforeExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	expectRunScriptReadOnlyAllowed(t, e)
	e.advanceTo(workflow.StageDesign)
	expectRunScriptReadOnlyAllowed(t, e)
	e.advanceTo(workflow.StagePlan)
	expectRunScriptReadOnlyAllowed(t, e)
}

func expectRunScriptWriteRefused(t *testing.T, e *env) {
	t.Helper()
	blk, mutated := e.engine.OnToolCall(e.ctx, runScriptCall(t, `{"code":"package main","write":true}`))
	if blk == nil || !blk.Block || !strings.Contains(blk.Reason, "run_script with write=true is only allowed in the Execute stage") || mutated != nil {
		t.Fatalf("run_script write=true = %+v %v, want refusal before Execute", blk, mutated)
	}
}

func TestRunScriptWriteIsRefusedBeforeExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	expectRunScriptWriteRefused(t, e)
	e.advanceTo(workflow.StageDesign)
	expectRunScriptWriteRefused(t, e)
	e.advanceTo(workflow.StagePlan)
	expectRunScriptWriteRefused(t, e)
}

func TestRunScriptWriteIsAllowedInExecute(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	blk, mutated := e.engine.OnToolCall(e.ctx, runScriptCall(t, `{"code":"package main","write":true}`))
	if blk != nil || mutated != nil {
		t.Fatalf("run_script write=true in Execute = %+v %v, want allowed", blk, mutated)
	}
}
