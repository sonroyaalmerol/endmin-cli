package call

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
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
	if len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("called %+v, want %+v", calls, want)
	}
}

func TestStartHandsValidArgsToTheHostAsTheBriefsArgs(t *testing.T) {
	typed := []adapter.Type{{Name: "ops", Title: "Ops", Input: contract.For[struct {
		Target string `json:"target"`
	}]()}}
	var calls []adapter.Call
	tool := Tool(typed, Home, func(c adapter.Call) error {
		calls = append(calls, c)
		return nil
	})
	res, err := tool.Run(context.Background(), json.RawMessage(`{"workflow":"ops","task":"restart nginx","args":{"target":"web1"}}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("result %+v, %v; want the valid args accepted", res, err)
	}
	if len(calls) != 1 || string(calls[0].Brief.Args) != `{"target":"web1"}` {
		t.Fatalf("called %+v; want the args reach Brief.Args as sent", calls)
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
	if text := tool.Spec.Prompt.String(); !strings.Contains(text, "- ops (Ops)") || strings.Contains(text, "- coding") || !strings.Contains(text, "`workflow_start`") {
		t.Fatalf("prompt = %s", text)
	}
	if !Lending(workflows, Home).Tool(adapter.Deps{}).Spec.Prompt.Empty() {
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

func TestStartRefusesArgsThatTheInputSchemaRefuses(t *testing.T) {
	typed := []adapter.Type{{Name: "ops", Title: "Ops", Input: contract.For[struct {
		Target string `json:"target"`
	}]()}}
	var calls []adapter.Call
	tool := Tool(typed, Home, func(c adapter.Call) error {
		calls = append(calls, c)
		return nil
	})
	res, err := tool.Run(context.Background(), json.RawMessage(`{"workflow":"ops","task":"restart nginx","args":{"target":3}}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Text, "/target") || len(calls) != 0 {
		t.Fatalf("result %+v, %v, called %v; want a refusal that names /target before any call", res, err, calls)
	}
}

func TestStartRefusesArgsForAWorkflowThatTakesNone(t *testing.T) {
	res, calls := start(t, `{"workflow":"ops","task":"restart nginx","args":{"target":"web1"}}`)
	if !res.IsError || len(calls) != 0 {
		t.Fatalf("result %+v, called %v; want a refusal for args a workflow without an input schema does not take", res, calls)
	}
}

func TestStartTakesNullArgsForAWorkflowWithoutInput(t *testing.T) {
	res, calls := start(t, `{"workflow":"ops","task":"restart nginx","args":null}`)
	if res.IsError || len(calls) != 1 || calls[0].Brief.Args != nil {
		t.Fatalf("result %+v, called %+v; want null args accepted as no args for a workflow without input", res, calls)
	}
}

func TestListPrintsTheInputSchemaOfAWorkflowThatTakesArgs(t *testing.T) {
	typed := []adapter.Type{{Name: "ops", Title: "Ops", Description: "Operating live systems.", Input: contract.For[struct {
		Target string `json:"target"`
	}]()}, {Name: "coding", Title: "Coding", Description: "Changes to software."}}
	lines := strings.Split(List(typed), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `Args: {`) || !strings.Contains(lines[0], `"target"`) || strings.Contains(lines[1], "Args:") {
		t.Fatalf("list = %q; want the input schema on the ops line only", List(typed))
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
