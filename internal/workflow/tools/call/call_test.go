package call

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

var workflows = []adapter.Type{
	{Name: "coding", Title: "Coding", Description: "Changes to software.", Entries: []adapter.Entry{{Name: "research", Description: "facts are missing"}, {Name: "design", Description: "an approach must be chosen"}}},
	{Name: "ops", Title: "Ops", Description: "Operating live systems."},
}

func start(t *testing.T, args string) (adapter.ToolResult, []adapter.Call) {
	t.Helper()
	return startAs(t, Home, args)
}

func startAs(t *testing.T, borrower, args string) (adapter.ToolResult, []adapter.Call) {
	t.Helper()
	var calls []adapter.Call
	tool := Tool(workflows, borrower, func(c adapter.Call) error {
		calls = append(calls, c)
		return nil
	})
	res, err := tool.Run(context.Background(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res, calls
}

func TestStartHandsAValidCallToTheHost(t *testing.T) {
	res, calls := start(t, `{"workflow":"Coding","task":"Split the scheduler.","entry":"Design","context":"Keep the API.","from":" run-abc "}`)
	if res.IsError || !res.Terminate {
		t.Fatalf("result = %+v", res)
	}
	want := adapter.Call{Workflow: "coding", Brief: adapter.Brief{Task: "Split the scheduler.", Entry: "design", Context: "Keep the API.", From: "run-abc"}}
	if len(calls) != 1 || calls[0].Workflow != want.Workflow || calls[0].Brief != want.Brief {
		t.Fatalf("called %+v, want %+v", calls, want)
	}
}

func TestStartRefusesWhatCannotStart(t *testing.T) {
	for _, args := range []string{
		`{"workflow":"sysadmin","task":"x"}`,
		`{"workflow":"coding","task":"x","entry":"deploy"}`,
		`{"workflow":"coding","task":"  "}`,
		`{"workflow":"coding","task":"x","extra":1}`,
	} {
		res, calls := start(t, args)
		if !res.IsError || len(calls) != 0 {
			t.Fatalf("%s: result %+v, called %v; want a correctable error", args, res, calls)
		}
	}
	tool := Tool(workflows, Home, func(adapter.Call) error { return context.Canceled })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"workflow":"ops","task":"restart nginx"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Text, context.Canceled.Error()) {
		t.Fatalf("a refused start must reach the model: %+v, %v", res, err)
	}
}

// A workflow calling another says why, and cannot name itself.
func TestAWorkflowCallsTheOthersAndSaysWhy(t *testing.T) {
	lending := Lending(workflows, "coding")
	tool := lending.Tool(adapter.Deps{})
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Workflow struct{ Enum []string } `json:"workflow"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Spec.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if strings.Join(schema.Properties.Workflow.Enum, ",") != "ops" || !strings.Contains(strings.Join(schema.Required, ","), "why") {
		t.Fatalf("schema = %+v", schema)
	}
	if text := lending.Prompt.String(); !strings.Contains(text, "- ops (Ops)") || strings.Contains(text, "- coding") || !strings.Contains(text, "`workflow_start`") {
		t.Fatalf("prompt = %s", text)
	}
	if !Lending(workflows, Home).Prompt.Empty() {
		t.Fatal("home's own prompt says how it hands work on")
	}
	callable := []adapter.Type{workflows[1]}
	tool = Tool(callable, "coding", func(adapter.Call) error { return nil })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"workflow":"ops","task":"start postgres"}`), nil)
	if err != nil || !res.IsError {
		t.Fatalf("a call without why: %+v, %v", res, err)
	}
	res, calls := startAs(t, "coding", `{"workflow":"ops","task":"start postgres","why":"the tests need a database"}`)
	if res.IsError || len(calls) != 1 || calls[0].Why != "the tests need a database" {
		t.Fatalf("result %+v, calls %+v", res, calls)
	}
}

func TestTheSchemaListsEveryWorkflowAndEntry(t *testing.T) {
	var got struct {
		Properties struct {
			Workflow struct{ Enum []string } `json:"workflow"`
			Entry    struct{ Enum []string } `json:"entry"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema(workflows, Home), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Properties.Workflow.Enum, ",") != "coding,ops" || strings.Join(got.Properties.Entry.Enum, ",") != "research,design" {
		t.Fatalf("schema = %+v", got)
	}
}
