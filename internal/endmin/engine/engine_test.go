package engine_test

import (
	"encoding/json"
	"testing"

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
