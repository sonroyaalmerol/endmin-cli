package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

var _ ListItem = (*PlanItem)(nil)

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
