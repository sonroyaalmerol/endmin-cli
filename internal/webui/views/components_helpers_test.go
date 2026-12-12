package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{0, "—"},
		{320 * time.Millisecond, "320ms"},
		{999 * time.Millisecond, "999ms"},
		{8 * time.Second, "8s"},
		{59*time.Second + 900*time.Millisecond, "59s"},
		{70 * time.Second, "1m 10s"},
		{time.Hour + 2*time.Minute, "1h 2m"},
	}
	for _, tc := range cases {
		if got := FormatDuration(tc.in); got != tc.want {
			t.Fatalf("FormatDuration(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCwdLabel(t *testing.T) {
	cases := map[string]string{
		"":                        "Choose folder",
		"/home/rex/endmin-agent":  "endmin-agent",
		"/home/rex/endmin-agent/": "endmin-agent",
		"/":                       "/",
		"relative/path":           "path",
	}
	for in, want := range cases {
		if got := CwdLabel(in); got != want {
			t.Fatalf("CwdLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToolDisplayLabel(t *testing.T) {
	cases := []struct {
		name  string
		tool  ToolView
		label string
		want  string
	}{
		{
			name:  "bridged discover worker",
			tool:  ToolView{Kind: "other", Title: "mcp_workflow_discover_worker", Input: `{"server":"workflow","tool":"discover_worker","arguments":{"task":"map the repo"}}`},
			label: "Delegated to scout",
			want:  "map the repo",
		},
		{
			name:  "bridged read",
			tool:  ToolView{Kind: "read", Title: "mcp_workflow_workflow_read", Input: `{"server":"workflow","tool":"workflow_read","arguments":{"path":"internal/webui/views/stream.templ"}}`},
			label: "Read",
			want:  "internal/webui/views/stream.templ",
		},
		{
			name:  "bridged ls",
			tool:  ToolView{Kind: "other", Name: "mcp_workflow_workflow_ls", Input: `{"server":"workflow","tool":"workflow_ls","arguments":{"path":"runs"}}`},
			label: "Listed",
			want:  "runs",
		},
		{
			name:  "bridged grep",
			tool:  ToolView{Kind: "other", Name: "mcp_workflow_grep", Input: `{"server":"workflow","tool":"grep","arguments":{"pattern":"needle"}}`},
			label: "Searched",
			want:  "needle",
		},
		{
			name:  "bridged bash",
			tool:  ToolView{Kind: "execute", Name: "mcp_workflow_bash", Input: `{"server":"workflow","tool":"bash","arguments":{"command":"go test ./..."}}`},
			label: "Ran",
			want:  "go test ./...",
		},
		{
			name:  "bridged handoff",
			tool:  ToolView{Kind: "other", Name: "mcp_workflow_workflow_handoff", Input: `{"server":"workflow","tool":"workflow_handoff","arguments":{"path":"runs/run-1/handoff.md"}}`},
			label: "Handoff",
			want:  "runs/run-1/handoff.md",
		},
		{
			name:  "target equal to label is dropped",
			tool:  ToolView{Kind: "other", Name: "mcp_workflow_workflow_ls"},
			label: "Listed",
			want:  "",
		},
		{
			name:  "native execute keeps command",
			tool:  ToolView{Kind: "execute", Name: "execute", Title: `rg -n "composer-foot|grid-template-columns" internal/webui/static/app.css`, Command: `rg -n "composer-foot|grid-template-columns" internal/webui/static/app.css`, Input: `{"command":"rg -n \"composer-foot|grid-template-columns\" internal/webui/static/app.css"}`},
			label: "Ran",
			want:  `rg -n "composer-foot|grid-template-columns" internal/webui/static/app.css`,
		},
		{
			name:  "native edit keeps location when title is the path",
			tool:  ToolView{Kind: "edit", Name: "custom_tool", Title: "internal/webui/static/app.css", Locations: []string{"internal/webui/static/app.css"}},
			label: "Edited",
			want:  "internal/webui/static/app.css",
		},
		{
			name:  "bridged execute falls back to nested command",
			tool:  ToolView{Kind: "execute", Name: "mcp_workflow_bash", Title: "mcp_workflow_bash", Input: `{"server":"workflow","tool":"bash","arguments":{"command":"go vet ./internal/webui/..."}}`},
			label: "Ran",
			want:  "go vet ./internal/webui/...",
		},
		{
			name:  "bridged edit keeps location when title is the path",
			tool:  ToolView{Kind: "other", Name: "mcp_workflow_apply_patch", Title: "internal/webui/static/app.css", Locations: []string{"internal/webui/static/app.css"}},
			label: "Edited",
			want:  "internal/webui/static/app.css",
		},
	}
	for _, tc := range cases {
		label, target := ToolDisplayLabel(tc.tool)
		if label != tc.label || target != tc.want {
			t.Fatalf("%s: ToolDisplayLabel = (%q, %q), want (%q, %q)", tc.name, label, target, tc.label, tc.want)
		}
	}
}

func TestMCPToolVerb(t *testing.T) {
	cases := map[string]string{
		"ls":                 "Listed",
		"workflow_ls":        "Listed",
		"glob_files":         "Listed",
		"find":               "Listed",
		"grep":               "Searched",
		"grep_search":        "Searched",
		"workflow_grep":      "Searched",
		"web_search":         "Searched",
		"ollama_web_search":  "Searched",
		"get_search_content": "Searched",
		"code_symbols":       "Searched",
		"code_callers":       "Searched",
		"code_callees":       "Searched",
		"code_definition":    "Searched",
		"code_impact":        "Searched",
		"get_symbols":        "Searched",
		"read":               "Read",
		"read_file":          "Read",
		"workflow_read":      "Read",
		"bash":               "Ran",
		"edit":               "Edited",
		"write":              "Edited",
		"apply_patch":        "Edited",
		"web_fetch":          "Fetched",
		"fetch_content":      "Fetched",
		"ollama_web_fetch":   "Fetched",
		"discover_worker":    "Delegated to scout",
		"workflow_handoff":   "Handoff",
		"tools":              "Tools",
		"calls":              "Calls",
		"urls":               "Urls",
		"web_search_notes":   "Web search notes",
		"custom_thing":       "Custom thing",
	}
	for name, want := range cases {
		if got := mcpToolVerb(name); got != want {
			t.Fatalf("mcpToolVerb(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestActivityText(t *testing.T) {
	cases := map[string]string{
		"Running mcp_workflow_discover_worker": "discover_worker",
		"Running discover_worker":              "discover_worker",
		"Running checks":                       "checks",
		"Waiting for you":                      "for your input",
		"Completed in 8s":                      "in 8s",
		"Failed after 2s":                      "after 2s",
		"Idle — send a follow-up":              "send a follow-up",
		"Thinking…":                            "Thinking…",
		"Working…":                             "Working…",
	}
	for in, want := range cases {
		if got := ActivityText(in); got != want {
			t.Fatalf("ActivityText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestThinkingLabel(t *testing.T) {
	start := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		it   StreamItem
		want string
	}{
		{name: "streaming", it: StreamItem{Streaming: true, Started: start, Time: start.Add(4 * time.Second)}, want: "Thinking…"},
		{name: "finished", it: StreamItem{Started: start, Time: start.Add(3 * time.Second)}, want: "Thought for 3s"},
		{name: "rounds down", it: StreamItem{Started: start, Time: start.Add(3400 * time.Millisecond)}, want: "Thought for 3s"},
		{name: "rounds up", it: StreamItem{Started: start, Time: start.Add(3600 * time.Millisecond)}, want: "Thought for 4s"},
		{name: "rounds half up", it: StreamItem{Started: start, Time: start.Add(1500 * time.Millisecond)}, want: "Thought for 2s"},
		{name: "sub-second floor", it: StreamItem{Started: start, Time: start.Add(200 * time.Millisecond)}, want: "Thought for 1s"},
		{name: "missing times", it: StreamItem{}, want: "Thought for 1s"},
	}
	for _, tc := range cases {
		if got := ThinkingLabel(tc.it); got != tc.want {
			t.Fatalf("%s: ThinkingLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestHumanizeEventType(t *testing.T) {
	cases := map[string]string{
		"session_start":    "Session start",
		"policy_violation": "Policy violation",
		"message_chunk":    "Message chunk",
		"tool_call":        "Tool call",
	}
	for in, want := range cases {
		if got := HumanizeEventType(in); got != want {
			t.Fatalf("HumanizeEventType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBreakPath(t *testing.T) {
	var buf bytes.Buffer
	if err := BreakPath("runs/run-1/<script>").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := "runs/<wbr>run-1/<wbr>&lt;script&gt;"
	if buf.String() != want {
		t.Fatalf("BreakPath = %q, want %q", buf.String(), want)
	}
}

func TestRunStatusAggregate(t *testing.T) {
	var buf bytes.Buffer
	if err := RunStatus(StatusView{AggRunning: 2}, "").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	for _, want := range []string{"2 running", `href="/workspace"`, "bg-endfield-volt"} {
		if !strings.Contains(html, want) {
			t.Fatalf("aggregate status missing %q: %s", want, html)
		}
	}

	buf.Reset()
	if err := RunStatus(StatusView{}, "").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), "IDLE") {
		t.Fatalf("idle status missing: %s", buf.String())
	}
}

func TestWorkflowRunStateLabel(t *testing.T) {
	cases := []struct {
		run  WorkflowRun
		want string
	}{
		{WorkflowRun{Completed: true}, "COMPLETED"},
		{WorkflowRun{HasState: true}, "ACTIVE"},
		{WorkflowRun{}, "UNKNOWN"},
	}
	for _, tc := range cases {
		if got := workflowRunStateLabel(tc.run); got != tc.want {
			t.Fatalf("workflowRunStateLabel(%+v) = %q, want %q", tc.run, got, tc.want)
		}
	}
}
