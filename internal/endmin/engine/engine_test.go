package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestExecuteAndCommandDispatch(t *testing.T) {
	e := newEnv(t)
	_, err := e.engine.Execute(e.ctx, "unknown_tool", "call", nil, nil)
	expectError(t, err, `unknown tool "unknown_tool"`)
	err = e.engine.RunCommand(e.ctx, "unknown-command", "")
	expectError(t, err, `unknown command "unknown-command"`)

	_, err = e.execute("implement_worker", `{"prompt":"do it"}`)
	expectError(t, err, worker.ErrImplementerStage)
	_, err = e.execute("discover_worker", `{"prompt":"Review","stage":"review"}`)
	expectError(t, err, worker.ErrDiscoverRunID)
	_, err = e.execute("workflow_start", `{"task":5}`)
	if err == nil {
		t.Fatal("invalid parameters must fail")
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-workers", ""))
	e.expectNotify("info", "No worker activity logs yet.")

	var updates []string
	e.set(func() { e.geminiRemaining = 0.5 })
	res, err := e.engine.Execute(e.ctx, "discover_worker", "watch", json.RawMessage(`{"prompt":"Audit","model":"gemini-4-hydrogen-low"}`), func(text string) { updates = append(updates, text) })
	must(t, err)
	if res.IsError || res.Text == "" || len(updates) == 0 || res.Terminate {
		t.Fatalf("discover_worker = %+v updates = %q", res, updates)
	}
	if res.Details["model"] != "gemini-4-hydrogen-low" || res.Details["exitCode"] != 0 {
		t.Fatalf("details = %+v", res.Details)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-workers", ""))
	if len(e.fake.Editors) != 1 {
		t.Fatalf("workflow-workers must open the log: %+v", e.fake.Editors)
	}
}

func TestOnBeforeCompactDelegates(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	res := e.engine.OnBeforeCompact(e.ctx, engine.CompactionEvent{Reason: "overflow"})
	if !res.Cancel || len(e.fake.Notifies) != 0 {
		t.Fatalf("non-manual compaction inside a stage must cancel silently: %+v %v", res, e.fake.Notifies)
	}
	e.fake.SetHasUI(false)
	res = e.engine.OnBeforeCompact(e.ctx, engine.CompactionEvent{Reason: "manual"})
	if !res.Cancel {
		t.Fatalf("without a UI the dedicated summary fails closed: %+v", res)
	}
	e.expectNotify("warning", "Compaction cancelled: complete not scripted. No primary-model fallback.")

	e.fake.SetHasUI(true)
	e.fake.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		if req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
			return ports.CompleteResponse{}, errors.New("unexpected model " + req.Model.Key())
		}
		return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: "Summary."}}, Usage: []byte(`{"totalTokens":7}`)}, nil
	}
	res = e.engine.OnBeforeCompact(e.ctx, engine.CompactionEvent{Reason: "manual", Transcript: "user: hi", ModifiedPaths: []string{"a.go"}})
	if res.Cancel || res.Summary != "Summary.\n\nModified paths tracked by endmin-cli: a.go" || res.ModelID != "glm-5.3-flash" || res.Provider != "zai" || string(res.Usage) != `{"totalTokens":7}` {
		t.Fatalf("compaction = %+v", res)
	}
	if saved, err := availability.LoadReplacement(e.agentDir, role.Compactor); err != nil || saved != nil {
		t.Fatalf("no replacement expected: %+v %v", saved, err)
	}
	if id != e.marker().ID {
		t.Fatalf("compaction must not touch the stage")
	}
}

func TestOnBeforeCompactOutsideStage(t *testing.T) {
	e := newEnv(t)
	e.fake.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		return ports.CompleteResponse{StopReason: "error", ErrorMessage: "429 quota"}, nil
	}
	res := e.engine.OnBeforeCompact(e.ctx, engine.CompactionEvent{Reason: "overflow"})
	if !res.Cancel {
		t.Fatalf("a failed dedicated summary must cancel: %+v", res)
	}
	e.expectNotify("warning", "Compaction cancelled: zai/glm-5.3-flash did not complete (error). No primary-model fallback.")
	saved, err := availability.LoadReplacement(e.agentDir, role.Compactor)
	must(t, err)
	if saved == nil || saved.Blocked != "zai/glm-5.3-flash" || saved.BlockedPool != "zai" {
		t.Fatalf("replacement = %+v", saved)
	}
}
