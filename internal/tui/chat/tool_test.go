package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/anim"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

var _ list.Item = (*ToolItem)(nil)

func TestToolDisplayName(t *testing.T) {
	cases := map[string]string{
		"Run mcp_workflow_workflow_read": "workflow_read",
		"mcp_fs_read_file":               "read_file",
		"Run ls -la":                     "Run ls -la",
		"Edit foo.go":                    "Edit foo.go",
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
	raw = json.RawMessage(`{"zeta":"z","alpha":"a\nb"}`)
	if got := ToolArgsLine(raw); got != "alpha=a b zeta=z" {
		t.Fatalf("fallback args = %q", got)
	}
}

func toolContent(lines int) []ToolContent {
	body := make([]string, 0, lines)
	for i := 1; i <= lines; i++ {
		body = append(body, fmt.Sprintf("tool output line %02d with a little extra detail", i))
	}
	block := ContentBlock{Type: "text", Text: strings.Join(body, "\n")}
	return []ToolContent{{Type: "content", Content: &block}}
}

func toolItem(c *Chat, call ToolCall, at time.Time) *ToolItem {
	c.ApplyTool(call, at)
	items := c.Items()
	return items[len(items)-1].(*ToolItem)
}

func TestToolItemRunningShowsSpinnerAndArgs(t *testing.T) {
	c := New(testCommon())
	now := time.Unix(0, 0)
	c.SetNow(now)
	toolItem(c, ToolCall{
		ToolCallID: "1",
		Title:      "Run mcp_workflow_workflow_read",
		Status:     acp.ToolStatusInProgress,
		RawInput:   json.RawMessage(`{"path":"README.md"}`),
	}, now)
	got := plain(c.Render(80))
	if !strings.Contains(got, anim.Frame(now)+" workflow_read") {
		t.Fatalf("render = %q", got)
	}
	if !strings.Contains(got, "README.md") {
		t.Fatalf("missing args line: %q", got)
	}
}

func TestToolItemCompletedShowsDuration(t *testing.T) {
	start := time.Unix(1000, 0)
	c := New(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusInProgress}, start)
	c.ApplyTool(ToolCall{ToolCallID: "1", Status: acp.ToolStatusCompleted}, start.Add(3200*time.Millisecond))
	got := plain(c.Render(80))
	if !strings.Contains(got, "✓ read") || !strings.Contains(got, "· 3.2s") {
		t.Fatalf("render = %q", got)
	}
}

func TestToolItemInstantOmitsDuration(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: json.RawMessage(`{"output":"body"}`)}, now)
	got := plain(c.Render(80))
	if !strings.Contains(got, "✓ read") {
		t.Fatalf("render = %q", got)
	}
	if strings.Contains(got, "· 0.0s") {
		t.Fatalf("instant tool kept a zero duration: %q", got)
	}
}

func TestToolItemCollapseAndExpansion(t *testing.T) {
	c := New(testCommon())
	lines := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	raw, err := json.Marshal(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "run", Status: acp.ToolStatusCompleted, RawOutput: raw}, time.Time{})
	collapsed := plain(c.Render(80))
	if !strings.Contains(collapsed, "… 5 more lines (click or ctrl+o)") {
		t.Fatalf("collapsed = %q", collapsed)
	}
	if !strings.Contains(collapsed, "line-5") || strings.Contains(collapsed, "line-6") {
		t.Fatalf("collapsed preview = %q", collapsed)
	}
	c.SetOptions(true, false)
	expanded := plain(c.Render(80))
	if strings.Contains(expanded, "more lines") {
		t.Fatalf("expanded kept the hint: %q", expanded)
	}
	for i := 1; i <= 10; i++ {
		if !strings.Contains(expanded, fmt.Sprintf("line-%d", i)) {
			t.Fatalf("expanded missing line-%d: %q", i, expanded)
		}
	}
}

func TestToolItemMergeByID(t *testing.T) {
	c := New(testCommon())
	start := time.Unix(1000, 0)
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusInProgress}, start)
	c.ApplyTool(ToolCall{ToolCallID: "1", Status: acp.ToolStatusCompleted, Content: toolContent(2)}, start.Add(1500*time.Millisecond))
	if c.Len() != 1 {
		t.Fatalf("items = %d, want 1", c.Len())
	}
	got := plain(c.Render(80))
	if !strings.Contains(got, "✓ read") || !strings.Contains(got, "· 1.5s") {
		t.Fatalf("render = %q", got)
	}
	if count := strings.Count(got, "tool output line 01"); count != 1 {
		t.Fatalf("body rendered %d times", count)
	}
}

func TestToolItemIDLessStartMerges(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "the result"})
	if err != nil {
		t.Fatal(err)
	}
	c := New(testCommon())
	c.ApplyTool(ToolCall{Title: "Run mcp_workflow_workflow_read", Status: acp.ToolStatusPending}, time.Time{})
	c.ApplyTool(ToolCall{ToolCallID: "t1", Status: acp.ToolStatusCompleted, RawOutput: raw}, time.Time{})
	if c.Len() != 1 {
		t.Fatalf("items = %d, want 1", c.Len())
	}
	item := c.Items()[0].(*ToolItem)
	if item.Tool().ToolCallID != "t1" {
		t.Fatalf("adopted id = %q", item.Tool().ToolCallID)
	}
	if count := strings.Count(plain(c.Render(80)), "the result"); count != 1 {
		t.Fatalf("body rendered %d times", count)
	}
}

func TestToolItemDistinctIDsStaySeparate(t *testing.T) {
	c := New(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "a", Title: "first", Status: acp.ToolStatusPending}, time.Time{})
	c.ApplyTool(ToolCall{ToolCallID: "b", Title: "second", Status: acp.ToolStatusPending}, time.Time{})
	if c.Len() != 2 {
		t.Fatalf("items = %d, want 2", c.Len())
	}
}

func TestToolItemDedupesRawOutput(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "full text here", "stdout": "full text"})
	if err != nil {
		t.Fatal(err)
	}
	c := New(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}, time.Time{})
	got := plain(c.Render(80))
	if !strings.Contains(got, "full text here") || strings.Contains(got, "full text\n") {
		t.Fatalf("contained part kept: %q", got)
	}
}

func TestToolItemBodyMatchesContentOnce(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "i need you to check for bugs"})
	if err != nil {
		t.Fatal(err)
	}
	block := ContentBlock{Type: "text", Text: "i need you to check for bugs"}
	c := New(testCommon())
	c.ApplyTool(ToolCall{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		Content:    []ToolContent{{Type: "content", Content: &block}},
		RawOutput:  raw,
	}, time.Time{})
	if count := strings.Count(plain(c.Render(80)), "i need you to check for bugs"); count != 1 {
		t.Fatalf("body rendered %d times", count)
	}
}

func TestToolItemPanelFitsWidth(t *testing.T) {
	lines := make([]string, 0, 80)
	for i := 1; i <= 80; i++ {
		lines = append(lines, fmt.Sprintf("line-%d %s", i, strings.Repeat("x", 60)))
	}
	raw, err := json.Marshal(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{40, 120} {
		c := New(testCommon())
		c.ApplyTool(ToolCall{
			ToolCallID: "1",
			Title:      "Run mcp_workflow_workflow_read",
			Status:     acp.ToolStatusCompleted,
			RawInput:   json.RawMessage(`{"path":"README.md"}`),
			RawOutput:  raw,
		}, time.Time{})
		for i, line := range strings.Split(c.Render(width), "\n") {
			if got := ansi.StringWidth(line); got > width {
				t.Fatalf("width %d line %d = %d", width, i, got)
			}
		}
	}
}

func TestToolItemClippedPreviewOffersTheExpandHint(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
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

func TestToolItemUsesThePanelBackground(t *testing.T) {
	st := styles.New()
	commonStyles := &common.Common{Styles: &st}
	panelPrefix, _ := common.BgCodes(st.Tool.Panel)
	for _, status := range []string{acp.ToolStatusPending, acp.ToolStatusCompleted, acp.ToolStatusFailed} {
		c := New(commonStyles)
		c.ApplyTool(ToolCall{ToolCallID: "1", Title: "Run mcp_fs_read_file", Status: status, RawOutput: json.RawMessage(`{"output":"body"}`)}, time.Time{})
		if out := c.Render(80); !strings.Contains(out, panelPrefix) {
			t.Fatalf("%s: missing panel background: %q", status, out)
		}
	}
}

func TestToolItemFailureUsesTheErrorStyle(t *testing.T) {
	c := New(testCommon())
	c.ApplyTool(ToolCall{ToolCallID: "1", Title: "read", Status: acp.ToolStatusFailed, RawOutput: json.RawMessage(`{"output":"boom"}`)}, time.Time{})
	collapsed := plain(c.Render(80))
	if !strings.Contains(collapsed, "✗ read") {
		t.Fatalf("render = %q", collapsed)
	}
}
