package engine_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func guidanceAllowed(t *testing.T, reason string) []string {
	t.Helper()
	const head, tail = " use: ", ". Next: "
	start := strings.Index(reason, head)
	end := strings.Index(reason, tail)
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("reason %q lacks an allowed list and a next step", reason)
	}
	return strings.Split(reason[start+len(head):end], ", ")
}

func expectGuided(t *testing.T, blk *workflow.Block, next string, active []string) {
	t.Helper()
	if blk == nil || !blk.Block {
		t.Fatal("want a block")
	}
	reason := blk.Reason
	if !strings.Contains(reason, ". In ") {
		t.Fatalf("reason %q does not name the stage", reason)
	}
	allowed := guidanceAllowed(t, reason)
	if len(allowed) == 0 || allowed[0] == "" {
		t.Fatalf("reason %q lists no allowed tools", reason)
	}
	for _, name := range allowed {
		if !contains(active, name) {
			t.Fatalf("reason %q lists the inactive tool %q; active are %v", reason, name, active)
		}
	}
	if !strings.Contains(reason, "Next: "+next) {
		t.Fatalf("reason %q does not point to %q", reason, next)
	}
}

func expectGuidance(t *testing.T, blk *workflow.Block, prefix, next string, active []string) {
	t.Helper()
	if blk == nil || !blk.Block {
		t.Fatalf("want a block starting with %q", prefix)
	}
	reason := blk.Reason
	if !strings.HasPrefix(reason, prefix) {
		t.Fatalf("reason %q does not start with %q", reason, prefix)
	}
	if !strings.HasPrefix(reason, prefix+". In ") {
		t.Fatalf("reason %q does not name the stage after the sentinel", reason)
	}
	allowed := guidanceAllowed(t, reason)
	if len(allowed) == 0 || allowed[0] == "" {
		t.Fatalf("reason %q lists no allowed tools", reason)
	}
	for _, name := range allowed {
		if !contains(active, name) {
			t.Fatalf("reason %q lists the inactive tool %q; active are %v", reason, name, active)
		}
	}
	if !strings.Contains(reason, "Next: "+next) {
		t.Fatalf("reason %q does not point to %q", reason, next)
	}
}

func contains(list []string, want string) bool {
	return slices.Contains(list, want)
}

func TestGuidanceRefusalsNameActiveTools(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	call := func(tool string, input map[string]any) *workflow.Block {
		t.Helper()
		blk, mutated := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: tool, Input: input})
		if mutated != nil {
			t.Fatalf("%s %v rewrote its input", tool, input)
		}
		return blk
	}

	expectGuidance(t, call("read", map[string]any{"path": "retry.go"}), workflow.ErrReadResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("ls", map[string]any{}), workflow.ErrListResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("grep", map[string]any{"path": e.project}), workflow.ErrListResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("bash", map[string]any{"command": "ls"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())
	expectGuidance(t, call("write", map[string]any{"path": "new.go", "content": "x"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())

	e.advanceTo(workflow.StageDesign)
	expectGuidance(t, call("read", map[string]any{"path": ".git/config"}), workflow.ErrReadStageBlocked, workflow.NextResearchHandoff, e.activeTools())
	expectGuided(t, call("ls", map[string]any{"path": ".git"}), workflow.NextResearchHandoff, e.activeTools())
	expectGuidance(t, call("bash", map[string]any{"command": "ls"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())

	e.advanceTo(workflow.StagePlan)
	expectGuided(t, call("glob_files", map[string]any{"path": e.store.Workspace()}), workflow.NextResearchHandoff, e.activeTools())
}

func TestGuidanceMissingWorkspaceFile(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	blk, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": "missing.go"}})
	if blk == nil || !blk.Block {
		t.Fatal("want a block for a missing workspace file")
	}
	want := "No such file in the workspace: missing.go. Use discover_worker to locate files."
	if blk.Reason != want {
		t.Fatalf("missing workspace read = %q, want %q", blk.Reason, want)
	}
	missing := "also-missing.go"
	e.advanceTo(workflow.StageDesign)
	blk, _ = e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": missing}})
	if blk == nil || !blk.Block {
		t.Fatal("want a block for a missing design file")
	}
	if strings.Contains(blk.Reason, "discover_worker") {
		t.Fatalf("the design refusal must not send the model to discover_worker: %q", blk.Reason)
	}
	if !strings.HasPrefix(blk.Reason, workflow.ErrRunNotExistFmt) && !strings.Contains(blk.Reason, "No such file: "+missing) {
		t.Fatalf("design missing read = %q", blk.Reason)
	}
}

func TestWorkflowLsOnAFileKey(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	res, err := e.execute(engine.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, filepath.Join(e.store.RunDir(id), ".run")))
	must(t, err)
	text := strings.TrimSpace(res.Text)
	if strings.Contains(text, "\n") {
		t.Fatalf("workflow_ls on a file returned several entries: %q", res.Text)
	}
	if !strings.HasPrefix(text, ".run  ") || !strings.HasSuffix(text, "  file") {
		t.Fatalf("workflow_ls on a file = %q", res.Text)
	}
}
