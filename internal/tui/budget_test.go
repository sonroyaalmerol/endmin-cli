package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

func budgetApp(t *testing.T, size goldenSize) Model {
	t.Helper()
	m := busyApp(t, size)
	applyEvent(m.tr, goldenToolStart(fixedNow(), acp.ToolCallUpdate{
		ToolCallID: "tc-budget",
		Title:      "Run mcp_workflow_workflow_read",
		Status:     acp.ToolStatusInProgress,
		RawInput:   []byte(`{"path":"README.md"}`),
	}))
	m.pending = []pendingInput{
		{text: strings.Repeat("first queued prompt text ", 3), kind: pendingSteer},
		{text: "second queued prompt", kind: pendingFollow},
		{text: "third queued prompt", kind: pendingSteer},
	}
	m.statuses = map[string]string{"run": strings.Repeat("busy status ", 8)}
	return m
}

func assertFrameBudget(t *testing.T, m Model, size goldenSize) {
	t.Helper()
	content := m.View().Content
	assertFits(t, "frame", content, size.W)
	if rows := common.VisualRows(content, size.W); rows > size.H {
		t.Fatalf("frame rows = %d, want <= %d", rows, size.H)
	}
	if !strings.Contains(stripped(content), "Streaming the answer") {
		t.Fatalf("frame lost the live region: %q", stripped(content))
	}
}

func TestFrameBudgetAtGoldenSizes(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(goldenSizeName("busy-completer", size), func(t *testing.T) {
			m := budgetApp(t, size)
			m.ed.setValue("/")
			m.refreshCompletion()
			assertFrameBudget(t, m, size)
		})
		t.Run(goldenSizeName("busy-selector", size), func(t *testing.T) {
			m := budgetApp(t, size)
			m.openModelSelector()
			assertFrameBudget(t, m, size)
		})
	}
}

func TestFrameBudgetShrinksEditorWhenShort(t *testing.T) {
	m := budgetApp(t, goldenSize{W: 40, H: 20})
	m.pending = nil
	m.statuses = nil
	m.comp.close()
	m.resize(40)
	m.height = 8
	m.layout.resize(8)
	m.relayout()
	content := m.View().Content
	if rows := common.VisualRows(content, 40); rows > 8 {
		t.Fatalf("short frame rows = %d, want <= 8", rows)
	}
	assertFits(t, "short-frame", content, 40)
}

func TestFrameBudgetCollapsesQueued(t *testing.T) {
	m := budgetApp(t, goldenSize{W: 40, H: 20})
	m.ed.setValue("")
	m.comp.close()
	parts := m.chrome(maxChromeLevel)
	queued := ""
	for _, part := range parts {
		if strings.Contains(stripped(part), "queued") {
			queued = part
		}
	}
	if !strings.Contains(stripped(queued), "↳ 3 queued") {
		t.Fatalf("queued summary = %q", stripped(queued))
	}
	if strings.Contains(stripped(queued), "\n") {
		t.Fatalf("queued summary spans lines: %q", stripped(queued))
	}
}

func TestDialogFrameFitsAtGoldenSizes(t *testing.T) {
	m, _, _ := newTestApp(t)
	sel := dialog.NewSelector(&m.ui.st, "budget", "Models", selectorItemsFromStrings([]string{"alpha", "beta"}), false)
	for _, size := range goldenSizes {
		m.resize(size.W)
		m.height = size.H
		assertFits(t, "dialog", sel.Render(size.W), size.W)
	}
}
