package home

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

var workflows = []adapter.Type{
	{Name: "coding", Title: "Coding", Description: "Changes to software.", Entries: []adapter.Entry{{Name: "research", Description: "facts are missing"}, {Name: "design", Description: "an approach must be chosen"}}},
	{Name: "ops", Title: "Ops", Description: "Operating live systems."},
}

func start(t *testing.T, args string) (adapter.ToolResult, []string, []adapter.Brief) {
	t.Helper()
	var names []string
	var briefs []adapter.Brief
	tool := startTool(workflows, func(name string, brief adapter.Brief) error {
		names = append(names, name)
		briefs = append(briefs, brief)
		return nil
	})
	res, err := tool.Run(context.Background(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res, names, briefs
}

func TestStartHandsAValidBriefToTheHost(t *testing.T) {
	res, names, briefs := start(t, `{"workflow":"Coding","task":"Split the scheduler.","entry":"Design","context":"Keep the API.","from":" run-abc "}`)
	if res.IsError || !res.Terminate {
		t.Fatalf("result = %+v", res)
	}
	want := adapter.Brief{Task: "Split the scheduler.", Entry: "design", Context: "Keep the API.", From: "run-abc"}
	if len(names) != 1 || names[0] != "coding" || briefs[0] != want {
		t.Fatalf("began %v %+v, want coding %+v", names, briefs, want)
	}
}

func TestStartRefusesWhatCannotStart(t *testing.T) {
	for _, args := range []string{
		`{"workflow":"sysadmin","task":"x"}`,
		`{"workflow":"coding","task":"x","entry":"deploy"}`,
		`{"workflow":"coding","task":"  "}`,
		`{"workflow":"coding","task":"x","extra":1}`,
	} {
		res, names, _ := start(t, args)
		if !res.IsError || len(names) != 0 {
			t.Fatalf("%s: result %+v, began %v; want a correctable error", args, res, names)
		}
	}
	tool := startTool(workflows, func(string, adapter.Brief) error { return context.Canceled })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"workflow":"ops","task":"restart nginx"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Text, context.Canceled.Error()) {
		t.Fatalf("a refused start must reach the model: %+v, %v", res, err)
	}
}

func TestTheSchemaListsEveryWorkflowAndEntry(t *testing.T) {
	var schema struct {
		Properties struct {
			Workflow struct{ Enum []string } `json:"workflow"`
			Entry    struct{ Enum []string } `json:"entry"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(startSchema(workflows), &schema); err != nil {
		t.Fatal(err)
	}
	if strings.Join(schema.Properties.Workflow.Enum, ",") != "coding,ops" || strings.Join(schema.Properties.Entry.Enum, ",") != "research,design" {
		t.Fatalf("schema = %+v", schema)
	}
}

func TestThePromptNamesEachWorkflow(t *testing.T) {
	text := Type(workflows).Prompt.String()
	for _, want := range []string{"- coding (Coding): Changes to software. Entries: research, when facts are missing; design, when an approach must be chosen.", "- ops (Ops): Operating live systems.", "`workflow_start`"} {
		if !strings.Contains(text, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
}

func TestOneRequestChangesAFewFilesAtMost(t *testing.T) {
	dir := t.TempDir()
	kit, err := toolkit.NewDriver(nil, toolkit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Driver{Driver: kit, cwd: func() string { return dir }}
	edit := func(tool, path string) *adapter.Block {
		block, _ := d.OnToolCall(context.Background(), adapter.ToolCallEvent{ToolName: tool, Input: map[string]any{"path": path}})
		return block
	}
	for i, path := range []string{"a.go", "b.go", "c.go"} {
		if block := edit([]string{"edit", "write_file", "edit_file"}[i], path); block != nil {
			t.Fatalf("change %d refused: %+v", i, block)
		}
	}
	if block := edit("edit", filepath.Join(dir, "a.go")); block != nil {
		t.Fatalf("a file already changed counts once: %+v", block)
	}
	if block := edit("write", "d.go"); block == nil || !strings.Contains(block.Reason, StartName) {
		t.Fatalf("a fourth file must point at %s: %+v", StartName, block)
	}
	if block := edit("read_file", "e.go"); block != nil {
		t.Fatalf("reads are not counted: %+v", block)
	}
	d.OnInput(context.Background(), adapter.InputEvent{Text: "next request"})
	if block := edit("write", "d.go"); block != nil {
		t.Fatalf("a new request starts its count again: %+v", block)
	}
}
