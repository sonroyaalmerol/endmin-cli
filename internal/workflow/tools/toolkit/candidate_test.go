package toolkit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestAWholeWorkflowTaskIsRefusedOnceAndSingleGoesThrough(t *testing.T) {
	var got []string
	inner := Tool{
		Spec: adapter.ToolSpec{Name: "ops_task", Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{"task":{"type":"string"}}}`)},
		Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			got = append(got, string(params))
			return Text("done"), nil
		},
	}
	tool := WholeWorkflow(inner, func(task string) bool { return strings.Contains(task, "deploy") }, "call the ops workflow")
	if !strings.Contains(string(tool.Spec.Parameters), `"single"`) || !json.Valid(tool.Spec.Parameters) {
		t.Fatalf("schema = %s", tool.Spec.Parameters)
	}
	run := func(params string) adapter.ToolResult {
		res, err := tool.Run(t.Context(), json.RawMessage(params), nil)
		must.OK(t, err)
		return res
	}
	if res := run(`{"task":"read the logs"}`); res.IsError || len(got) != 1 {
		t.Fatalf("a single task was refused: %+v", res)
	}
	if res := run(`{"task":"deploy the api to staging"}`); !res.IsError || res.Text != "call the ops workflow" || len(got) != 1 {
		t.Fatalf("first deploy = %+v", res)
	}
	if res := run(`{"task":"deploy the api  to staging"}`); res.IsError || len(got) != 2 {
		t.Fatalf("the same task again was refused twice: %+v", res)
	}
	if res := run(`{"task":"deploy the worker","single":true}`); res.IsError || got[2] != `{"task":"deploy the worker"}` {
		t.Fatalf("single = %+v, passed %s", res, got[2])
	}
}
