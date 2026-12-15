package tui

import (
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"strings"
	"testing"
	"time"
)

var _ ListItem = (*PlanItem)(nil)

func TestPlanItemRendersStatusIcons(t *testing.T) {
	c := NewChat(testCommon())
	c.ApplyPlan([]PlanEntry{
		{Content: "done step", Status: "completed"},
		{Content: "current step", Status: "in_progress"},
		{Content: "later step", Status: "pending"},
	})
	view := plain(c.Render(80))
	if !strings.Contains(view, "✓ done step") {
		t.Fatalf("view = %q", view)
	}
	if !strings.Contains(view, "◐ current step") {
		t.Fatalf("view = %q", view)
	}
	if !strings.Contains(view, "○ later step") {
		t.Fatalf("view = %q", view)
	}
}

func TestPlanItemMergesUpdates(t *testing.T) {
	c := NewChat(testCommon())
	c.ApplyPlan([]PlanEntry{{Content: "first", Status: "pending"}})
	c.ApplyPlan([]PlanEntry{{Content: "first", Status: "completed"}})
	if c.Len() != 1 {
		t.Fatalf("items = %d, want 1", c.Len())
	}
	if !strings.Contains(plain(c.Render(80)), "✓ first") {
		t.Fatalf("render = %q", plain(c.Render(80)))
	}
}

func TestPlanItemEmptyRendersNothing(t *testing.T) {
	c := NewChat(testCommon())
	c.ApplyPlan(nil)
	if got := c.Render(80); got != "" {
		t.Fatalf("render = %q", got)
	}
}

func spacingWidths() []int {
	return []int{20, 40, 60, 120}
}

func spacingCommon() (*Common, *Markdown) {
	c := testCommon()
	return c, NewMarkdown(*c.Styles)
}

func spacingItems(t *testing.T) map[string]ListItem {
	t.Helper()
	c, md := spacingCommon()
	text := strings.Repeat("long running content that keeps wrapping past the edge ", 4)
	user := NewUserItem(c, md, text)
	assistant := NewAssistantItem(c, md, "")
	assistant.Append(text)
	assistant.RevealAll()
	thinking := NewThinkingItem(c, md, "")
	thinking.Append(text)
	thinking.RevealAll()
	tool := NewToolItem(c, md, "", ToolCall{
		ToolCallID: "1",
		Title:      "Run mcp_workflow_workflow_read",
		Status:     acp.ToolStatusCompleted,
		RawInput:   json.RawMessage(`{"path":"` + text + `"}`),
		RawOutput:  json.RawMessage(`"` + text + `"`),
	}, true, time.Unix(0, 0))
	notice := NewNoticeItem(c, md, "warning", text, "")
	rendered := NewNoticeItem(c, md, "", "plain", text)
	banner := NewBannerItem(c, md, "── Stage: "+text, "", "")
	plan := NewPlanItem(c, md, "")
	plan.SetEntries([]PlanEntry{{Content: text, Status: "in_progress"}})
	return map[string]ListItem{
		"user":      user,
		"assistant": assistant,
		"thinking":  thinking,
		"tool":      tool,
		"notice":    notice,
		"rendered":  rendered,
		"banner":    banner,
		"plan":      plan,
	}
}

func TestItemsFitTheContentWidth(t *testing.T) {
	items := spacingItems(t)
	for _, width := range spacingWidths() {
		inner := ContentWidth(width)
		for name, item := range items {
			out := item.Render(inner)
			if out == "" {
				t.Fatalf("%s at %d rendered nothing", name, width)
			}
			assertFits(t, name, out, inner)
		}
	}
}

func TestChatOwnsGutterIndentPanelsAndGap(t *testing.T) {
	c := NewChat(testCommon())
	c.PushUser("hello")
	c.PushNotice("info", "note")
	c.ApplyTool(ToolCall{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		RawInput:   json.RawMessage(`{"path":"README.md"}`),
		RawOutput:  json.RawMessage(`"body"`),
	}, time.Unix(0, 0))
	out := c.Render(40)
	if strings.HasPrefix(out, "\n") || strings.HasSuffix(out, "\n") {
		t.Fatalf("render has outer blank lines: %q", out)
	}
	lines := strings.Split(out, "\n")
	empty := 0
	for i, line := range lines {
		if line != "" {
			continue
		}
		empty++
		if i == 0 || i == len(lines)-1 || lines[i-1] == "" || lines[i+1] == "" {
			t.Fatalf("blank line %d is not a single block gap: %q", i, out)
		}
	}
	if empty != 2 {
		t.Fatalf("blank lines = %d, want one between each of three blocks: %q", empty, out)
	}
	userPrefix, _ := BgCodes(c.common.Styles.Chat.UserMessage)
	toolPrefix, _ := BgCodes(c.common.Styles.Tool.Panel)
	for _, line := range lines {
		if line == "" {
			continue
		}
		plainLine := plain(line)
		switch {
		case strings.Contains(plainLine, "hello"):
			if !strings.HasPrefix(line, userPrefix) {
				t.Fatalf("user panel line lacks the background: %q", line)
			}
		case strings.Contains(plainLine, "read") || strings.Contains(plainLine, "README.md") || strings.Contains(plainLine, "body"):
			if !strings.HasPrefix(line, toolPrefix) {
				t.Fatalf("tool panel line lacks the background: %q", line)
			}
		}
		if strings.Contains(plainLine, "note") {
			if !strings.HasPrefix(plainLine, " ") || strings.HasPrefix(plainLine, "  ") {
				t.Fatalf("notice gutter = %q", plainLine)
			}
		}
		if strings.Contains(plainLine, "README.md") || strings.Contains(plainLine, "body") {
			if !strings.HasPrefix(plainLine, "   ") || strings.HasPrefix(plainLine, "    ") {
				t.Fatalf("tool body indent = %q", plainLine)
			}
		}
		if strings.Contains(plainLine, "read") {
			if !strings.HasPrefix(plainLine, " ") || strings.HasPrefix(plainLine, "  ") {
				t.Fatalf("tool header gutter = %q", plainLine)
			}
		}
	}
}

func TestPaneledItemsExposeTheirStyle(t *testing.T) {
	c, md := spacingCommon()
	if got := NewUserItem(c, md, "x").Panel(); got.GetBackground() != c.Styles.Chat.UserMessage.GetBackground() {
		t.Fatalf("user panel = %v", got)
	}
	if got := NewToolItem(c, md, "", ToolCall{}, false, time.Time{}).Panel(); got.GetBackground() != c.Styles.Tool.Panel.GetBackground() {
		t.Fatalf("tool panel = %v", got)
	}
}

func TestChatGapIsConfigurable(t *testing.T) {
	c := NewChat(testCommon())
	c.PushNotice("info", "one")
	c.PushNotice("info", "two")
	c.SetGap(0)
	if out := c.Render(40); strings.Contains(out, "\n\n") {
		t.Fatalf("gap 0 kept a blank line: %q", out)
	}
	c.SetGap(2)
	if got := strings.Count(c.Render(40), "\n\n\n"); got != 1 {
		t.Fatalf("gap 2 separators = %d", got)
	}
}

func TestLabelFitsTheContentWidth(t *testing.T) {
	c := NewChat(testCommon())
	c.SetModelContext("a-very-long-model-name-that-never-fits-in-a-narrow-terminal", "primary")
	c.Append(newStub("a-very-long-model-name-that-never-fits-in-a-narrow-terminal", RoleMember, "answer"))
	assertFits(t, "label", c.Render(20), 20)
}
