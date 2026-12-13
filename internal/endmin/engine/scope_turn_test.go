package engine_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type scopeTurnCall struct {
	stage    string
	contract string
	summary  string
}

type fakeScopeTurn struct {
	mu     sync.Mutex
	drift  bool
	reason string
	err    error
	calls  []scopeTurnCall
}

func (f *fakeScopeTurn) Turn(_ context.Context, stage, contract, summary string) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, scopeTurnCall{stage: stage, contract: contract, summary: summary})
	if f.err != nil {
		return true, "", f.err
	}
	return !f.drift, f.reason, nil
}

func (f *fakeScopeTurn) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeScopeTurn) lastCall() scopeTurnCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return scopeTurnCall{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeScopeTurn) setDrift(drift bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drift = drift
}

func (e *env) scopeTurnEnv(turn engine.ScopeTurn, mode string, every int) {
	e.t.Helper()
	models := e.withLLM(endmintest.TestPrefs())
	models.Scope = &modelconfig.Scope{Mode: mode, EveryTurns: every}
	e.engine = engine.New(e.fake, e.runner, llm.DefaultDoer(), engine.Config{
		AgentDir:  e.agentDir,
		Models:    models,
		ScopeTurn: turn,
	})
}

func (e *env) scopeCall(path string) *workflow.Block {
	e.t.Helper()
	block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: engine.ToolWorkflowLs, Input: map[string]any{"path": path}})
	return block
}

func (e *env) scopeCallID(path, id string) *workflow.Block {
	e.t.Helper()
	block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ID: id, ToolName: engine.ToolWorkflowLs, Input: map[string]any{"path": path}})
	return block
}

func (e *env) scopeUsage() {
	e.t.Helper()
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 10, CompletionTokens: 5})
}

func (e *env) scopeCheck(n int) *workflow.Block {
	e.t.Helper()
	e.scopeCall(fmt.Sprintf("./pre%d", n))
	e.scopeUsage()
	return e.scopeCall(fmt.Sprintf("./post%d", n))
}

func TestScopeTurnIsSkippedWhenOff(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits project source"}
	e.scopeTurnEnv(turn, modelconfig.ScopeOff, 1)
	e.startResearch(startPrompt)
	before := len(e.messages())
	for i := range 8 {
		e.scopeUsage()
		if block := e.scopeCall(fmt.Sprintf("./p%d", i)); block != nil {
			t.Fatalf("off mode blocked a call: %+v", block)
		}
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0", turn.count())
	}
	if got := len(e.messages()); got != before {
		t.Fatalf("messages = %d, want %d", got, before)
	}
}

func TestScopeTurnCountsDuplicateCallsOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCall("./a")
	e.scopeCall("./a")
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the next call", turn.count())
	}
	e.scopeCall("./a")
	if turn.count() != 0 {
		t.Fatalf("a repeated call must not spend the due check: checks = %d", turn.count())
	}
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated call once", summary)
	}
	e.scopeUsage()
	e.scopeCall("./c")
	if turn.count() != 2 {
		t.Fatalf("checks = %d, want 2", turn.count())
	}
}

func TestScopeTurnCountsCallsWithDistinctIDs(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCallID("./a", "x1")
	e.scopeCallID("./a", "x2")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 2 {
		t.Fatalf("summary = %q, want both calls", summary)
	}
}

func TestScopeTurnCountsCallsWithTheSameIDOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCallID("./a", "x1")
	e.scopeCallID("./a", "x1")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated id once", summary)
	}
}

func TestScopeTurnCountsCallsWithoutIDsOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCall("./a")
	e.scopeCall("./a")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated call once", summary)
	}
}

func TestScopeTurnCountsToolUsingTurns(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 2)
	e.startResearch(startPrompt)
	e.scopeUsage()
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("turns without tool calls spent the interval: checks = %d", turn.count())
	}
	e.scopeCall("./a")
	e.scopeUsage()
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the interval", turn.count())
	}
	e.scopeCall("./b")
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("the check must wait for the next call: checks = %d", turn.count())
	}
	e.scopeCall("./c")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	call := turn.lastCall()
	if call.stage != "research" {
		t.Fatalf("stage = %q, want research", call.stage)
	}
	if !strings.Contains(call.contract, workflow.Stages[workflow.StageResearch].Label) {
		t.Fatalf("contract = %q, want the research contract", call.contract)
	}
	for _, want := range []string{`"path":"./a"`, `"path":"./b"`, `"path":"./c"`} {
		if !strings.Contains(call.summary, want) {
			t.Fatalf("summary = %q, want %q", call.summary, want)
		}
	}
}

func TestScopeTurnFallsBackToToolCalls(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	for i := range 3 {
		e.scopeCall(fmt.Sprintf("./p%d", i))
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the fallback turn", turn.count())
	}
	e.scopeCall("./p3")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1 after four distinct calls", turn.count())
	}
}

func TestScopeTurnWarnsAndSteersOnDrift(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits the project source in Design"}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	id := e.startResearch(startPrompt)
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("warn mode must not block a call: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises = %d, want 0", st.Revises)
	}
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	label := workflow.Stages[workflow.StageResearch].Label
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, turn.reason))
	last := e.lastMessage()
	if last.Opts.DeliverAs != engine.DeliverAsSteer {
		t.Fatalf("message = %+v, want a steer", last)
	}
	if !strings.Contains(last.Text, fmt.Sprintf(workflow.ErrScopeDriftFmt, label, turn.reason)) {
		t.Fatalf("steer = %q, want the stage and the reason", last.Text)
	}
}

func TestScopeTurnEnforcesAfterTwoConsecutiveDrifts(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "rewrites the plan in Execute"}
	e.scopeTurnEnv(turn, modelconfig.ScopeEnforce, 1)
	id := e.startResearch(startPrompt)
	label := workflow.Stages[workflow.StageResearch].Label
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("the first drift must steer, not block: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after one drift = %d, want 0", st.Revises)
	}
	if last := e.lastMessage(); last.Opts.DeliverAs != engine.DeliverAsSteer {
		t.Fatalf("first drift message = %+v, want a steer", last)
	}
	block := e.scopeCheck(2)
	if block == nil || !block.Block {
		t.Fatalf("the second consecutive drift = %+v, want a block", block)
	}
	if st := e.readState(id); st.Revises != 1 {
		t.Fatalf("state after two drifts = %+v, want one revise", st)
	}
	last := e.lastMessage()
	if !strings.Contains(last.Text, fmt.Sprintf(workflow.ReviseHeadFmt, label, turn.reason)) {
		t.Fatalf("revise message = %q", last.Text)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, turn.reason))
}

func TestScopeTurnResetsDriftOnInScopeVerdict(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "advances the stage early"}
	e.scopeTurnEnv(turn, modelconfig.ScopeEnforce, 1)
	id := e.startResearch(startPrompt)
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("the first drift must steer: %+v", block)
	}
	turn.setDrift(false)
	if block := e.scopeCheck(2); block != nil {
		t.Fatalf("an in-scope verdict must pass: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after the reset = %d, want 0", st.Revises)
	}
	turn.setDrift(true)
	if block := e.scopeCheck(3); block != nil {
		t.Fatalf("the drift counter must reset after an in-scope verdict: %+v", block)
	}
	if block := e.scopeCheck(4); block == nil {
		t.Fatal("the second drift after the reset must revise")
	}
	if st := e.readState(id); st.Revises != 1 {
		t.Fatalf("revises = %d, want 1", st.Revises)
	}
	if turn.count() != 4 {
		t.Fatalf("checks = %d, want 4", turn.count())
	}
}

func TestScopeTurnErrorsLeaveTheAgentAlone(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{err: context.DeadlineExceeded}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 1)
	e.startResearch(startPrompt)
	before := len(e.messages())
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("a failed check must not steer: %+v", block)
	}
	if len(e.fake.Notifies) != 0 {
		t.Fatalf("notifies = %+v, want none", e.fake.Notifies)
	}
	if got := len(e.messages()); got != before {
		t.Fatalf("messages = %d, want %d", got, before)
	}
	if !slices.Equal(e.eventKinds(), []string{}) {
		t.Fatalf("events = %v, want none", e.eventKinds())
	}
}
