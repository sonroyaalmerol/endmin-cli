package webui

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDescribeTool(t *testing.T) {
	cases := []struct {
		name  string
		value toolCallData
		verb  string
		title string
	}{
		{
			name:  "mcp read",
			value: toolCallData{Title: "mcp_workflow_workflow_read", Kind: "read", RawInput: json.RawMessage(`{"server":"workflow","tool":"workflow_read","arguments":{"path":"stages/01_research/CONTEXT.md"}}`)},
			verb:  "read",
			title: "Read stages/01_research/CONTEXT.md",
		},
		{
			name:  "list",
			value: toolCallData{Title: "mcp_workflow_workflow_ls", Kind: "search", RawInput: json.RawMessage(`{"server":"workflow","tool":"workflow_ls","arguments":{"path":"/tmp/flowtest/ws"}}`)},
			verb:  "list",
			title: "Listed /tmp/flowtest/ws",
		},
		{
			name:  "run",
			value: toolCallData{Name: "bash", Kind: "execute", RawInput: json.RawMessage(`{"command":"go test ./..."}`)},
			verb:  "run",
			title: "Ran `go test ./...`",
		},
		{
			name:  "line range",
			value: toolCallData{Name: "read_file", Kind: "read", RawInput: json.RawMessage(`{"path":"main.go","offset":10,"limit":20}`)},
			verb:  "read",
			title: "Read main.go (lines 10–29)",
		},
		{
			name:  "search",
			value: toolCallData{Name: "grep_search", Kind: "search", RawInput: json.RawMessage(`{"pattern":"func main","path":"src"}`)},
			verb:  "search",
			title: "Searched for `func main` in src",
		},
		{
			name:  "edit",
			value: toolCallData{Name: "edit_file", Kind: "edit", RawInput: json.RawMessage(`{"path":"main.go"}`)},
			verb:  "edit",
			title: "Edited main.go",
		},
		{
			name:  "write",
			value: toolCallData{Name: "write_file", Kind: "edit", RawInput: json.RawMessage(`{"path":"out.txt"}`)},
			verb:  "write",
			title: "Wrote out.txt",
		},
		{
			name:  "delete",
			value: toolCallData{Name: "delete", Kind: "delete", RawInput: json.RawMessage(`{"path":"tmp"}`)},
			verb:  "delete",
			title: "Deleted tmp",
		},
		{
			name:  "fetch",
			value: toolCallData{Name: "web_fetch", Kind: "fetch", RawInput: json.RawMessage(`{"url":"https://example.com"}`)},
			verb:  "fetch",
			title: "Fetched https://example.com",
		},
		{
			name:  "web search",
			value: toolCallData{Name: "web_search", Kind: "search", RawInput: json.RawMessage(`{"query":"golang"}`)},
			verb:  "web",
			title: `Searched the web for "golang"`,
		},
		{
			name:  "workflow handoff",
			value: toolCallData{Title: "mcp_workflow_workflow_handoff", Kind: "other", RawInput: json.RawMessage(`{"server":"workflow","tool":"workflow_handoff","arguments":{"outcome":"advance"}}`)},
			verb:  "workflow",
			title: "Handed off the stage (outcome: advance)",
		},
		{
			name:  "human title",
			value: toolCallData{Title: "Run the tests", Kind: "execute"},
			verb:  "run",
			title: "Run the tests",
		},
		{
			name:  "unknown mcp tool",
			value: toolCallData{Title: "mcp_github_get_file"},
			verb:  "mcp",
			title: "Called github › Get file",
		},
		{
			name:  "unknown plain tool",
			value: toolCallData{Name: "list_issues"},
			verb:  "tool",
			title: "Called List issues",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verb, title := describeTool(tc.value)
			if verb != tc.verb || title != tc.title {
				t.Fatalf("describeTool = (%q, %q), want (%q, %q)", verb, title, tc.verb, tc.title)
			}
		})
	}
}

func TestDescribeToolArgs(t *testing.T) {
	value := toolCallData{Title: "mcp_workflow_workflow_read", RawInput: json.RawMessage(`{"server":"workflow","tool":"workflow_read","arguments":{"path":"a.txt"}}`)}
	name, args := toolArgs(value)
	if name != "read" {
		t.Fatalf("name = %q, want read", name)
	}
	if got := argString(args, "path"); got != "a.txt" {
		t.Fatalf("path = %q, want a.txt", got)
	}
}

func TestToolOutcome(t *testing.T) {
	cases := []struct {
		name    string
		value   toolCallData
		verb    string
		outcome string
		failed  bool
	}{
		{
			name:    "failed run with exit code",
			value:   toolCallData{Status: "failed", RawOutput: json.RawMessage(`{"exitCode":1,"stderr":"FAIL\nboom"}`)},
			verb:    "run",
			outcome: "failed (exit 1): FAIL",
			failed:  true,
		},
		{
			name:    "completed run exit zero",
			value:   toolCallData{Status: "completed", RawOutput: json.RawMessage(`{"exitCode":0}`)},
			verb:    "run",
			outcome: "ok (exit 0)",
			failed:  false,
		},
		{
			name:    "completed run non zero",
			value:   toolCallData{Status: "completed", RawOutput: json.RawMessage(`{"exitCode":2,"stderr":"bad"}`)},
			verb:    "run",
			outcome: "failed (exit 2): bad",
			failed:  true,
		},
		{
			name:    "completed non run",
			value:   toolCallData{Status: "completed"},
			verb:    "read",
			outcome: "ok",
			failed:  false,
		},
		{
			name:    "running",
			value:   toolCallData{Status: "in_progress"},
			verb:    "run",
			outcome: "",
			failed:  false,
		},
		{
			name:    "failed with content exit text",
			value:   toolCallData{Status: "failed", Content: []toolContentData{{Content: &contentBlockData{Text: "boom\nexit code: 3"}}}},
			verb:    "run",
			outcome: "failed (exit 3): boom",
			failed:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, failed := toolOutcome(tc.value, tc.verb)
			if outcome != tc.outcome || failed != tc.failed {
				t.Fatalf("toolOutcome = (%q, %t), want (%q, %t)", outcome, failed, tc.outcome, tc.failed)
			}
		})
	}
}

func TestFirstSentence(t *testing.T) {
	cases := []struct {
		text  string
		limit int
		want  string
	}{
		{"The task is trivial, skip scouting. More text follows.", 160, "The task is trivial, skip scouting"},
		{"First line\nsecond line", 160, "First line"},
		{"Is it ready? Yes it is.", 160, "Is it ready"},
		{"  padded  ", 160, "padded"},
		{"", 160, ""},
	}
	for _, tc := range cases {
		if got := firstSentence(tc.text, tc.limit); got != tc.want {
			t.Fatalf("firstSentence(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
	long := firstSentence(strings.Repeat("a", 400), 160)
	if count := len([]rune(long)); count > 160 {
		t.Fatalf("clipped sentence has %d runes, want <= 160", count)
	}
	if !strings.HasSuffix(long, "…") {
		t.Fatalf("clipped sentence = %q, want ellipsis", long)
	}
}

func TestHumanize(t *testing.T) {
	cases := map[string]string{
		"read_file":     "Read file",
		"workflow_read": "Workflow read",
		"":              "",
	}
	for input, want := range cases {
		if got := humanize(input); got != want {
			t.Fatalf("humanize(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine("\n  first  \nsecond"); got != "first" {
		t.Fatalf("firstLine = %q, want first", got)
	}
	if got := firstLine("   "); got != "" {
		t.Fatalf("firstLine = %q, want empty", got)
	}
}
