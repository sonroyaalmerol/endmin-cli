package tui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

var _ ListItem = (*ToolItem)(nil)

func TestToolDisplayName(t *testing.T) {
	cases := map[string]string{
		"Run mcp_workflow_workflow_read":            "workflow_read",
		"mcp_fs_read_file":                          "read_file",
		"Run ls -la":                                "Run ls -la",
		"Edit foo.go":                               "Edit foo.go",
		"MCP Tool workflow_read":                    "workflow_read",
		"Run mcp_workflow_workflow_read /README.md": "workflow_read /README.md",
	}
	for input, want := range cases {
		if got := ToolDisplayName(input); got != want {
			t.Fatalf("ToolDisplayName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestToolArgsLine(t *testing.T) {
	raw := json.RawMessage(`{"path":"README.md","command":"ls\n-la"}`)
	if got := ToolArgsLine(raw); got != "README.md" {
		t.Fatalf("args = %q", got)
	}
	for _, wrapped := range []string{
		`{"Arguments":{"path":"README.md"},"ServerName":"workflow","ToolName":"read_file"}`,
		`{"Arguments":"{\"path\":\"README.md\"}","ServerName":"workflow","ToolName":"read_file"}`,
	} {
		if got := ToolArgsLine(json.RawMessage(wrapped)); got != "README.md" {
			t.Fatalf("args of %s = %q", wrapped, got)
		}
	}
	raw = json.RawMessage(`{"zeta":"z","alpha":"a\nb"}`)
	if got := ToolArgsLine(raw); got != "alpha=a b zeta=z" {
		t.Fatalf("fallback args = %q", got)
	}
}

func TestToolItemClippedPreviewOffersTheExpandHint(t *testing.T) {
	c := NewChat(testCommon())
	block := ContentBlock{Type: "text", Text: strings.Repeat("y", 90) + "\n" + strings.Repeat("z", 90)}
	c.ApplyTool(ToolCall{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		Content:    []ToolContent{{Type: "content", Content: &block}},
	}, time.Time{})
	collapsed := plain(c.Render(40))
	if !strings.Contains(collapsed, "… (click or ctrl+o)") {
		t.Fatalf("collapsed = %q", collapsed)
	}
	if strings.Contains(collapsed, "more lines") {
		t.Fatalf("clipped preview reported hidden lines: %q", collapsed)
	}
	item := c.Items()[0].(*ToolItem)
	if !item.Toggle() {
		t.Fatal("a clipped preview is not toggleable")
	}
	expanded := plain(c.Render(40))
	if strings.Contains(expanded, "ctrl+o") {
		t.Fatalf("expanded kept the hint: %q", expanded)
	}
	if strings.Count(expanded, strings.Repeat("y", 20)) < 2 {
		t.Fatalf("expanded did not wrap the long line: %q", expanded)
	}
	for i, line := range strings.Split(c.Render(40), "\n") {
		if got := ansi.StringWidth(line); got > 40 {
			t.Fatalf("line %d width %d", i, got)
		}
	}
}

func TestToolItemClippedArgsOfferTheExpandHint(t *testing.T) {
	c := NewChat(testCommon())
	args := json.RawMessage(`{"command":"` + strings.Repeat("echo long-argument ", 8) + `"}`)
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "run", Status: acp.ToolStatusCompleted, RawInput: args}, time.Time{})
	collapsed := plain(c.Render(40))
	if !strings.Contains(collapsed, "… (click or ctrl+o)") {
		t.Fatalf("collapsed = %q", collapsed)
	}
	item := c.Items()[0].(*ToolItem)
	if !item.Toggle() {
		t.Fatal("long args are not toggleable")
	}
	expanded := plain(c.Render(40))
	if strings.Contains(expanded, "ctrl+o") {
		t.Fatalf("expanded kept the hint: %q", expanded)
	}
	if strings.Count(expanded, "echo long-argument") < 3 {
		t.Fatalf("expanded did not wrap the args: %q", expanded)
	}
	for i, line := range strings.Split(c.Render(40), "\n") {
		if got := ansi.StringWidth(line); got > 40 {
			t.Fatalf("line %d width %d", i, got)
		}
	}
	if !item.Toggle() {
		t.Fatal("an expanded block cannot collapse")
	}
	if again := plain(c.Render(40)); !strings.Contains(again, "… (click or ctrl+o)") {
		t.Fatalf("collapse lost the hint: %q", again)
	}
}

func TestToolItemShortBlockHasNoHint(t *testing.T) {
	c := NewChat(testCommon())
	c.ApplyTool(ToolCall{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		RawInput:   json.RawMessage(`{"path":"README.md"}`),
		RawOutput:  json.RawMessage(`{"output":"short body"}`),
	}, time.Time{})
	got := plain(c.Render(80))
	if strings.Contains(got, "ctrl+o") {
		t.Fatalf("short tool offered the hint: %q", got)
	}
	item := c.Items()[0].(*ToolItem)
	if item.Toggle() {
		t.Fatal("a fully visible tool is toggleable")
	}
}

func TestToolItemExpandedClippedBlockCollapsesAfterWidening(t *testing.T) {
	c := NewChat(testCommon())
	// Two wrapped lines preview fully at the wide width, so the block stops
	// overflowing once the terminal grows: collapsing must still be allowed.
	lines := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		lines = append(lines, strings.Repeat("w", 90))
	}
	block := ContentBlock{Type: "text", Text: strings.Join(lines, "\n")}
	c.ApplyTool(ToolCall{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		Content:    []ToolContent{{Type: "content", Content: &block}},
	}, time.Time{})
	if !strings.Contains(plain(c.Render(40)), "ctrl+o") {
		t.Fatalf("narrow render = %q", plain(c.Render(40)))
	}
	item := c.Items()[0].(*ToolItem)
	if !item.Toggle() {
		t.Fatal("a clipped preview is not toggleable")
	}
	wide := plain(c.Render(200))
	if strings.Contains(wide, "ctrl+o") {
		t.Fatalf("wide expanded render kept the hint: %q", wide)
	}
	if !item.Toggle() {
		t.Fatal("an expanded block cannot collapse after widening")
	}
	if got := plain(c.Render(200)); strings.Contains(got, "ctrl+o") {
		t.Fatalf("wide collapsed render kept the hint: %q", got)
	}
}

func TestToolItemFailureUsesTheErrorStyle(t *testing.T) {
	c := NewChat(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusFailed, RawOutput: json.RawMessage(`{"output":"boom"}`)}, time.Time{})
	rendered := c.Render(80)
	if collapsed := plain(rendered); !strings.Contains(collapsed, "● read") || !strings.Contains(collapsed, "⎿  boom") {
		t.Fatalf("render = %q", collapsed)
	}
	if errorDot := testCommon().Styles.Base.Error.Render("●"); !strings.Contains(rendered, errorDot) {
		t.Fatalf("render = %q, want the dot in the error style", rendered)
	}
}

func TestParseUnifiedDiffNumbersHunksAndFiles(t *testing.T) {
	files, ok := parseUnifiedDiff("diff --git a/a.go b/a.go\nindex 1..2 100644\n--- a/a.go\n+++ b/a.go\n@@ -10,2 +10,2 @@\n ctx\n-old\n+new\n@@ -30 +30,2 @@\n tail\n+more\n\\ No newline at end of file\ndiff --git a/new.go b/new.go\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+package x\n+\nreplaced 1 occurrence(s)")
	if !ok || len(files) != 2 {
		t.Fatalf("files = %+v, ok = %v", files, ok)
	}
	a := files[0]
	if a.path != "a.go" || a.added != 2 || a.removed != 1 || a.created {
		t.Fatalf("a.go = %+v", a)
	}
	want := []diffLine{{' ', 10, 10, "ctx"}, {'-', 11, 0, "old"}, {'+', 0, 11, "new"}, {kind: '~'}, {' ', 30, 30, "tail"}, {'+', 0, 31, "more"}}
	if !slices.Equal(a.lines, want) {
		t.Fatalf("a.go lines = %+v", a.lines)
	}
	if created := files[1]; created.path != "new.go" || !created.created || created.added != 2 {
		t.Fatalf("new.go = %+v", created)
	}
	if _, ok := parseUnifiedDiff("--- FAIL: TestX\nexit code: 1"); ok {
		t.Fatal("test output was taken for a diff")
	}
}

func TestFailedToolOutputIsNeverRenderedAsADiff(t *testing.T) {
	c := NewChat(testCommon())
	raw, _ := json.Marshal("--- a.go\n+++ a.go\n@@ -1 +1 @@\n-x\n+y")
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "edit_file", Status: acp.ToolStatusFailed, RawOutput: raw}, time.Time{})
	if text := plain(c.Render(80)); strings.Contains(text, "Updated") || !strings.Contains(text, "@@ -1 +1 @@") {
		t.Fatalf("render = %q", text)
	}
}

func TestWorkerActivityRoutesEachRunToItsOwnBlock(t *testing.T) {
	c := NewChat(testCommon())
	apply := func(worker string, activity workerActivityData) {
		activity.Worker, activity.Label = worker, "Scout "+worker
		c.ApplyWorker(activity, time.Time{})
	}
	apply("a", workerActivityData{Kind: "tool", ID: "1", Name: "scout_read", Text: `{"path":"a.go"}`})
	apply("b", workerActivityData{Kind: "tool", ID: "1", Name: "scout_read", Text: `{"path":"b.go"}`})
	apply("a", workerActivityData{Kind: "result", ID: "1", Text: "alpha body"})
	apply("b", workerActivityData{Done: true, Failed: true, Summary: "failed: out of turns"})
	if c.Len() != 2 {
		t.Fatalf("items = %d, want one block per worker", c.Len())
	}
	a, b := c.Items()[0].(*WorkerItem), c.Items()[1].(*WorkerItem)
	if text := plain(a.Render(80)); a.Final() || !strings.Contains(text, "alpha body") || !strings.Contains(text, "scout_read(a.go)") {
		t.Fatalf("worker a = %q", text)
	}
	rendered := b.Render(80)
	if !b.Final() || strings.Contains(plain(rendered), "alpha body") || !strings.Contains(rendered, testCommon().Styles.Base.Error.Render("●")) {
		t.Fatalf("worker b = %q, want a finished failed block without a's output", rendered)
	}
	apply("b", workerActivityData{Kind: "text", Text: "late step"})
	if c.Len() != 3 {
		t.Fatalf("items = %d, a step after the run ended must open a new block", c.Len())
	}
}

func TestALongWorkerShowsOnlyItsEnd(t *testing.T) {
	for expanded, limit := range map[bool]int{false: workerTailRows, true: workerMaxRows} {
		worker := longWorker(expanded)
		all := strings.Split(worker.inner.Render(100), "\n")
		tail, more := worker.inner.TailRows(100, limit)
		if !more || !slices.Equal(tail, all[len(all)-limit:]) {
			t.Errorf("expanded=%v: the last %d of %d rows are not what is shown (%d rows, more %v)", expanded, limit, len(all), len(tail), more)
		}
		if rows := strings.Count(worker.Render(100), "\n") + 1; rows > limit+3 {
			t.Errorf("expanded=%v: the block takes %d rows", expanded, rows)
		}
		if rest, more := worker.inner.TailRows(100, len(all)); more || !slices.Equal(rest, all) {
			t.Errorf("expanded=%v: a transcript that fits is not shown whole", expanded)
		}
	}
}
