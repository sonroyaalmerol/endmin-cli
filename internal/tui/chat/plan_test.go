package chat

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
)

var _ list.Item = (*PlanItem)(nil)

func TestPlanItemRendersStatusIcons(t *testing.T) {
	c := New(testCommon())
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
	c := New(testCommon())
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
	c := New(testCommon())
	c.ApplyPlan(nil)
	if got := c.Render(80); got != "" {
		t.Fatalf("render = %q", got)
	}
}
