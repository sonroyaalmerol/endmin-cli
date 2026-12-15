package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestFooterClipsLinesToWidth(t *testing.T) {
	st := newStyles()
	footer := footerState{
		cwd:      "/tmp/project",
		home:     "/tmp",
		model:    "deepseek/deepseek-chat",
		statuses: map[string]string{"run": strings.Repeat("x", 300)},
	}
	rendered := footer.render(testLayout(120, 40), st)
	lines := strings.Split(rendered, "\n")
	if len(lines) != 3 {
		t.Fatalf("footer lines = %d, want 3", len(lines))
	}
	for _, line := range lines {
		if width := VisualRows(line, 120); width != 1 {
			t.Fatalf("line = %q, width rows = %d", stripped(line), width)
		}
	}
	if !strings.Contains(stripped(lines[2]), "…") {
		t.Fatalf("status line = %q, want a clip marker", stripped(lines[2]))
	}
}

func TestFooterKeepsModelWhenStatsOverflow(t *testing.T) {
	st := newStyles()
	footer := footerState{
		model: "deepseek/deepseek-chat",
		usage: &usageData{Size: 1000, Used: 100, Meta: &usageMetaData{PromptTokens: 123456, CompletionTokens: 987654}},
	}
	plain := stripped(footer.statsLine(false, 40, st))
	if !strings.Contains(plain, "(deepseek) deepseek-chat") {
		t.Fatalf("stats line = %q, want the model label", plain)
	}
	if width := VisualRows(plain, 40); width != 1 {
		t.Fatalf("stats line rows = %d, want 1", width)
	}
}

func TestFooterClipsStageMarker(t *testing.T) {
	st := newStyles()
	footer := footerState{model: "antigravity/gemini-4-neon-high", primary: "antigravity/gemini-4-neon-medium"}
	plain := stripped(footer.statsLine(false, 20, st))
	if width := VisualRows(plain, 20); width != 1 {
		t.Fatalf("stats line rows = %d, want 1", width)
	}
}

func TestVisualRows(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		width int
		want  int
	}{
		{name: "empty", text: "", width: 80, want: 1},
		{name: "short", text: "abc", width: 80, want: 1},
		{name: "exact", text: "abc", width: 3, want: 1},
		{name: "wrap", text: "abcdef", width: 3, want: 2},
		{name: "wrap partial", text: "abcdefg", width: 3, want: 3},
		{name: "wide runes", text: "你好", width: 2, want: 2},
		{name: "wide runes fit", text: "你好", width: 4, want: 1},
		{name: "ansi", text: "\x1b[31mabcdef\x1b[0m", width: 3, want: 2},
		{name: "lines", text: "a\nbb\nccc", width: 80, want: 3},
		{name: "zero width", text: "abc", width: 0, want: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := VisualRows(tc.text, tc.width); got != tc.want {
				t.Fatalf("common.VisualRows(%q, %d) = %d, want %d", tc.text, tc.width, got, tc.want)
			}
		})
	}
}

func TestNewLayoutBreakpoints(t *testing.T) {
	cases := []struct {
		name    string
		width   int
		height  int
		want    int
		compact bool
		short   bool
	}{
		{name: "wide and tall", width: 120, height: 40, want: 120, compact: false, short: false},
		{name: "just below compact", width: 59, height: 40, want: 59, compact: true, short: false},
		{name: "compact edge", width: 60, height: 40, want: 60, compact: false, short: false},
		{name: "just below short", width: 120, height: 23, want: 120, compact: false, short: true},
		{name: "short edge", width: 120, height: 24, want: 120, compact: false, short: false},
		{name: "zero clamps", width: 0, height: 0, want: DefaultWidth, compact: false, short: true},
		{name: "tiny clamps", width: 5, height: 10, want: MinWidth, compact: true, short: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lay := NewLayout(tc.width, tc.height)
			if lay.Width != tc.want {
				t.Fatalf("width = %d, want %d", lay.Width, tc.want)
			}
			if lay.Compact != tc.compact {
				t.Fatalf("compact = %v, want %v", lay.Compact, tc.compact)
			}
			if lay.Short != tc.short {
				t.Fatalf("short = %v, want %v", lay.Short, tc.short)
			}
			if lay.Height != max(tc.height, 0) {
				t.Fatalf("height = %d, want %d", lay.Height, tc.height)
			}
		})
	}
}

func TestIndent(t *testing.T) {
	got := Indent("one\n\ntwo", 2)
	if got != "  one\n\n  two" {
		t.Fatalf("Indent = %q", got)
	}
	if got := Indent("", 2); got != "" {
		t.Fatalf("Indent empty = %q", got)
	}
}

func TestFirstFit(t *testing.T) {
	if got := FirstFit(40, "short", "a much longer candidate"); got != "short" {
		t.Fatalf("FirstFit = %q, want short", got)
	}
	long := "a much longer candidate"
	got := FirstFit(5, "too wide here", long)
	if ansi.StringWidth(got) > 5 {
		t.Fatalf("FirstFit fallback %q is too wide", got)
	}
	if got := FirstFit(5); got != "" {
		t.Fatalf("FirstFit with no candidates = %q", got)
	}
}

func TestHintsDropTrailing(t *testing.T) {
	hints := []string{"esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files"}
	got := Hints(40, " · ", hints...)
	if got != "esc interrupt · ctrl+c clear/exit" {
		t.Fatalf("Hints = %q", got)
	}
	if got := Hints(200, " · ", hints...); got != strings.Join(hints, " · ") {
		t.Fatalf("Hints wide = %q", got)
	}
	got = Hints(3, " · ", hints...)
	if ansi.StringWidth(got) > 3 {
		t.Fatalf("Hints first hint %q is too wide", got)
	}
}

func TestColumns(t *testing.T) {
	cases := []struct {
		name  string
		left  string
		right string
		width int
	}{
		{name: "wide", left: "left side", right: "right side", width: 120},
		{name: "narrow", left: "left side", right: "right side", width: 30},
		{name: "tiny", left: "left side", right: "right side", width: 10},
		{name: "right only", left: "", right: "right side", width: 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Columns(tc.left, tc.right, tc.width)
			if ansi.StringWidth(got) > tc.width {
				t.Fatalf("Columns(%q, %q, %d) = %q which is %d columns", tc.left, tc.right, tc.width, got, ansi.StringWidth(got))
			}
			if !strings.HasSuffix(got, tc.right) {
				t.Fatalf("Columns(%q, %q, %d) = %q lost the right column", tc.left, tc.right, tc.width, got)
			}
		})
	}
	got := Columns("left", "right", 20)
	if got != "left"+"           "+"right" {
		t.Fatalf("Columns pads to the width: %q", got)
	}
}

func testLayout(width, height int) Layout {
	return NewLayout(width, height)
}

func completerView(c *completer, width int) string {
	return c.view(testLayout(width, 40), newStyles(), CompleterMaxRows)
}

func assertFits(t *testing.T, name, out string, width int) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("%s line %d is %d columns, want <= %d: %q", name, i+1, got, width, line)
		}
	}
}

func resizeApp(m Model, size goldenSize) {
	m.resize(size.W)
	m.height = size.H
	m.relayout()
	m.lay = testLayout(size.W, size.H)
}

func TestWidgetViewFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.widgets["todo"] = []string{strings.Repeat("a long widget line ", 8), "short"}
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "widgets", m.widgetView(), size.W)
	}
}

func TestPageKeysScrollTheViewport(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.resize(40)
	m.height = 20
	for i := 0; i < 40; i++ {
		m.ui.tr.PushUser(fmt.Sprintf("message %02d", i))
	}
	m.relayout()
	if !m.follow {
		t.Fatal("the viewport should follow the tail")
	}
	bottom := m.top
	m = step(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.follow {
		t.Fatal("PgUp should stop following")
	}
	if m.top >= bottom {
		t.Fatalf("top = %d, want less than %d", m.top, bottom)
	}
	up := m.top
	m = step(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.top <= up {
		t.Fatalf("top = %d, want more than %d", m.top, up)
	}
}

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
	m.relayout()
	content := m.View().Content
	assertFits(t, "frame", content, size.W)
	if rows := VisualRows(content, size.W); rows > size.H {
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
	sel := NewSelector(&m.ui.st, "budget", "Models", DialogItemsFromStrings([]string{"alpha", "beta"}), false)
	for _, size := range goldenSizes {
		m.resize(size.W)
		m.height = size.H
		assertFits(t, "dialog", sel.Render(size.W), size.W)
	}
}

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

func toolItems(t *testing.T, m Model) []*ToolItem {
	t.Helper()
	out := make([]*ToolItem, 0, 2)
	for _, item := range m.tr.Items() {
		if tool, ok := item.(*ToolItem); ok {
			out = append(out, tool)
		}
	}
	return out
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
			rows := VisualRows(collapsed, m.width)
			m = step(t, m, ctrlKey('o'))
			expanded := stripped(m.tr.RenderAll(m.width))
			if strings.Contains(expanded, "ctrl+o") {
				t.Fatalf("render = %q, want the expanded body", expanded)
			}
			if VisualRows(expanded, m.width) <= rows {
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
