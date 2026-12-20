package coding_test

import (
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
