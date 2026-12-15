package tui

import (
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
)

func bodyToolCall(id, title string) core.Event {
	return core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: id,
		Title:      title,
		Kind:       acp.ToolKindExecute,
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"},
		}},
	}}
}

// clickCell presses and releases the left button on one cell, which is how a
// plain click reaches the app now that drag selection is wired in.
func clickCell(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	m = step(t, m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	return step(t, m, tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
}

func toolItems(t *testing.T, m Model) []*chat.ToolItem {
	t.Helper()
	out := make([]*chat.ToolItem, 0, 2)
	for _, item := range m.tr.Items() {
		if tool, ok := item.(*chat.ToolItem); ok {
			out = append(out, tool)
		}
	}
	return out
}

func TestCtrlOExpandsSettledTools(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: bodyToolCall("call-1", "first tool")})
	m = step(t, m, eventMsg{ev: bodyToolCall("call-2", "second tool")})
	resizeApp(m, goldenSize{W: 100, H: 40})
	collapsed := common.VisualRows(stripped(m.tr.RenderAll(m.width)), m.width)
	if !strings.Contains(stripped(m.tr.RenderAll(m.width)), "more lines") {
		t.Fatalf("render = %q", stripped(m.tr.RenderAll(m.width)))
	}
	m = step(t, m, ctrlKey('o'))
	expanded := stripped(m.tr.RenderAll(m.width))
	if strings.Contains(expanded, "more lines") {
		t.Fatalf("render = %q, want the expanded bodies", expanded)
	}
	if common.VisualRows(expanded, m.width) <= collapsed {
		t.Fatal("ctrl+o did not grow the transcript")
	}
	for _, tool := range toolItems(t, m) {
		if !tool.Expanded() {
			t.Fatalf("tool %q stayed collapsed", tool.Tool().Title)
		}
	}
}

func TestClickTogglesOneBlock(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: bodyToolCall("call-1", "first tool")})
	m = step(t, m, eventMsg{ev: bodyToolCall("call-2", "second tool")})
	resizeApp(m, goldenSize{W: 100, H: 40})
	m.tr.Settle()
	_, spans, _ := m.tr.RenderView(m.width, 0, 0)
	if len(spans) < 2 {
		t.Fatalf("spans = %#v", spans)
	}
	last := spans[len(spans)-1]
	top := m.viewportTop()
	if last.End <= top || last.Start-top >= m.viewH {
		t.Fatalf("the tool span %#v is outside the viewport top %d height %d", last, top, m.viewH)
	}
	m = clickCell(t, m, 3, last.Start-top)
	tools := toolItems(t, m)
	if len(tools) != 2 {
		t.Fatalf("tools = %d", len(tools))
	}
	if tools[0].Expanded() {
		t.Fatal("the click expanded the other block")
	}
	if !tools[1].Expanded() {
		t.Fatal("the click did not expand the block")
	}
	m = clickCell(t, m, 3, m.viewH)
	if !tools[1].Expanded() {
		t.Fatal("a chrome click changed a block")
	}
	clickCell(t, m, 3, last.Start-top)
	if tools[1].Expanded() {
		t.Fatal("the second click did not collapse the block")
	}
}

func TestWheelScrollsTheTranscript(t *testing.T) {
	m, _, _ := newTestApp(t)
	for i := 0; i < 12; i++ {
		m.tr.PushNotice("info", strings.Repeat("row ", 8))
	}
	resizeApp(m, goldenSize{W: 60, H: 20})
	m.relayout()
	if m.total <= m.viewH {
		t.Fatalf("total %d fits the viewport %d", m.total, m.viewH)
	}
	top := m.viewportTop()
	m = step(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if m.top != max(top-mouseScrollRows, 0) {
		t.Fatalf("top = %d, want %d", m.top, max(top-mouseScrollRows, 0))
	}
	if m.follow {
		t.Fatal("the wheel up kept the tail")
	}
	m = step(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m = step(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if !m.follow {
		t.Fatal("the wheel down did not return to the tail")
	}
}

func TestMouseCommandTogglesViewMode(t *testing.T) {
	m, _, _ := newTestApp(t)
	if m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("the mouse should start enabled")
	}
	m.ed.setValue("/mouse")
	m = step(t, m, enterKey())
	if m.View().MouseMode != tea.MouseModeNone {
		t.Fatal("the mouse stayed enabled")
	}
	if !strings.Contains(stripped(m.tr.RenderAll(m.width)), "mouse off") {
		t.Fatal("the command did not report the state")
	}
	m.ed.setValue("/mouse")
	m = step(t, m, enterKey())
	if m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("the mouse stayed disabled")
	}
}

func TestCtrlOResetsPerBlockToggles(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: bodyToolCall("call-1", "first tool")})
	m = step(t, m, eventMsg{ev: bodyToolCall("call-2", "second tool")})
	resizeApp(m, goldenSize{W: 100, H: 40})
	_, spans, _ := m.tr.RenderView(m.width, 0, 0)
	last := spans[len(spans)-1]
	m = clickCell(t, m, 3, last.Start-m.viewportTop())
	m = step(t, m, ctrlKey('o'))
	for _, tool := range toolItems(t, m) {
		if !tool.Expanded() {
			t.Fatalf("tool %q stayed collapsed", tool.Tool().Title)
		}
	}
	m = step(t, m, ctrlKey('o'))
	for _, tool := range toolItems(t, m) {
		if tool.Expanded() {
			t.Fatalf("tool %q stayed expanded", tool.Tool().Title)
		}
	}
}

// clippedToolCall reports a single-line body that cannot fit a narrow width, so
// the block is only expandable because it is clipped horizontally.
func clippedToolCall(id, title string) core.Event {
	return core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: id,
		Title:      title,
		Kind:       acp.ToolKindExecute,
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: strings.Repeat("clipped body ", 12)},
		}},
	}}
}

// longArgsToolCall reports arguments too wide for a narrow terminal with no body
// at all, which is the second way a block hides content.
func longArgsToolCall(id, title string) core.Event {
	return core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: id,
		Title:      title,
		Kind:       acp.ToolKindExecute,
		Status:     acp.ToolStatusCompleted,
		RawInput:   json.RawMessage(`{"command":"` + strings.Repeat("echo long-argument ", 8) + `"}`),
	}}
}

func TestCtrlOExpandsHorizontallyClippedTools(t *testing.T) {
	for name, ev := range map[string]core.Event{
		"clipped body": clippedToolCall("call-1", "clipped tool"),
		"long args":    longArgsToolCall("call-2", "args tool"),
	} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m = startTestRun(t, m)
			m = step(t, m, eventMsg{ev: ev})
			resizeApp(m, goldenSize{W: 60, H: 40})
			collapsed := stripped(m.tr.RenderAll(m.width))
			if !strings.Contains(collapsed, "ctrl+o") {
				t.Fatalf("render = %q, want an expand hint", collapsed)
			}
			rows := common.VisualRows(collapsed, m.width)
			m = step(t, m, ctrlKey('o'))
			expanded := stripped(m.tr.RenderAll(m.width))
			if strings.Contains(expanded, "ctrl+o") {
				t.Fatalf("render = %q, want the expanded body", expanded)
			}
			if common.VisualRows(expanded, m.width) <= rows {
				t.Fatal("ctrl+o did not grow the transcript")
			}
			for _, tool := range toolItems(t, m) {
				if !tool.Expanded() {
					t.Fatalf("tool %q stayed collapsed", tool.Tool().Title)
				}
			}
		})
	}
}

func TestClickExpandsHorizontallyClippedTool(t *testing.T) {
	m, _, _ := newTestApp(t)
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: clippedToolCall("call-1", "clipped tool")})
	resizeApp(m, goldenSize{W: 60, H: 40})
	m.tr.Settle()
	_, spans, _ := m.tr.RenderView(m.width, 0, 0)
	if len(spans) < 2 {
		t.Fatalf("spans = %#v", spans)
	}
	last := spans[len(spans)-1]
	m = clickCell(t, m, 3, last.Start-m.viewportTop())
	tools := toolItems(t, m)
	if len(tools) != 1 {
		t.Fatalf("tools = %d", len(tools))
	}
	if !tools[0].Expanded() {
		t.Fatal("the click did not expand the clipped block")
	}
	m = clickCell(t, m, 3, last.Start-m.viewportTop())
	if tools[0].Expanded() {
		t.Fatal("the second click did not collapse the block")
	}
}
