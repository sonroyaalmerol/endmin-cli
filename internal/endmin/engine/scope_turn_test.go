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

func (e *env) scopeCall() (*workflow.Block, map[string]any) {
	e.t.Helper()
	return e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: engine.ToolWorkflowLs, Input: map[string]any{"path": "."}})
}

func TestScopeTurnIsSkippedWhenOff(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits project source"}
	e.scopeTurnEnv(turn, modelconfig.ScopeOff, 1)
	e.startResearch(startPrompt)
	for range 5 {
		if block, _ := e.scopeCall(); block != nil {
			t.Fatalf("off mode blocked a call: %+v", block)
		}
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0", turn.count())
	}
}

func TestScopeTurnWarnsAndSteersOnDrift(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits the project source in Design"}
	e.scopeTurnEnv(turn, modelconfig.ScopeWarn, 2)
	e.startResearch(startPrompt)
	if block, _ := e.scopeCall(); block != nil {
		t.Fatalf("the first call must pass: %+v", block)
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the interval", turn.count())
	}
	block, mutated := e.scopeCall()
	if block == nil || !block.Block || mutated != nil {
		t.Fatalf("drift call = %+v %v, want a steering block", block, mutated)
	}
	if !strings.Contains(block.Reason, workflow.Stages[workflow.StageResearch].Label) || !strings.Contains(block.Reason, turn.reason) {
		t.Fatalf("steer = %q, want the stage and the reason", block.Reason)
	}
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
	if !strings.Contains(call.summary, engine.ToolWorkflowLs) || !strings.Contains(call.summary, `{"path":"."}`) {
		t.Fatalf("summary = %q, want the tool calls with their arguments", call.summary)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyScopeDriftFmt, workflow.Stages[workflow.StageResearch].Label, turn.reason))
}

func TestScopeTurnEnforceRevisesAfterTwoDrifts(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "rewrites the plan in Execute"}
	e.scopeTurnEnv(turn, modelconfig.ScopeEnforce, 1)
	id := e.startResearch(startPrompt)
	if block, _ := e.scopeCall(); block == nil {
		t.Fatal("the first drift must steer")
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after one drift = %d, want 0", st.Revises)
	}
	turn.setDrift(false)
	if block, _ := e.scopeCall(); block != nil {
		t.Fatalf("an in-scope verdict must pass: %+v", block)
	}
	turn.setDrift(true)
	if block, _ := e.scopeCall(); block == nil {
		t.Fatal("a drift after the reset must steer")
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after the reset = %d, want 0", st.Revises)
	}
	if block, _ := e.scopeCall(); block == nil {
		t.Fatal("the second consecutive drift must steer")
	}
	if st := e.readState(id); st.Revises != 1 {
		t.Fatalf("state after two drifts = %+v, want one revise", st)
	}
	last := e.lastMessage()
	if !strings.Contains(last.Text, fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[workflow.StageResearch].Label, turn.reason)) {
		t.Fatalf("revise message = %q", last.Text)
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
	block, mutated := e.scopeCall()
	if block != nil || mutated != nil {
		t.Fatalf("a failed check must not steer: %+v %v", block, mutated)
	}
	if len(e.fake.Notifies) != 0 {
		t.Fatalf("notifies = %+v, want none", e.fake.Notifies)
	}
	if !slices.Equal(e.eventKinds(), []string{}) {
		t.Fatalf("events = %v, want none", e.eventKinds())
	}
}
