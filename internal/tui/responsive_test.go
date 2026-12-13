package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func resizeApp(m Model, size goldenSize) {
	m.resize(size.W)
	m.height = size.H
	m.relayout()
	m.lay = testLayout(size.W, size.H)
}

func TestHeaderFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "header", m.header(), size.W)
	}
}

func TestFooterFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.stage = "implement"
	m.statuses = map[string]string{"run": strings.Repeat("busy status ", 20)}
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "footer", m.footerState().render(m.lay, m.st), size.W)
	}
}

func TestFooterShortHeightKeepsTheStatus(t *testing.T) {
	st := newStyles()
	footer := footerState{
		cwd:      "/home/tester/project",
		home:     "/home/tester",
		branch:   "main",
		stage:    "implement",
		model:    "deepseek/deepseek-chat",
		statuses: map[string]string{"run": "busy"},
	}
	rendered := footer.render(testLayout(40, 20), st)
	if lines := strings.Split(rendered, "\n"); len(lines) != 2 {
		t.Fatalf("footer lines = %d, want 2: %q", len(lines), stripped(rendered))
	}
	if !strings.Contains(stripped(rendered), "busy") {
		t.Fatalf("footer lost the status: %q", stripped(rendered))
	}
	assertFits(t, "footer-short", rendered, 40)
}

func TestFooterCompactWidthKeepsTheStatus(t *testing.T) {
	st := newStyles()
	footer := footerState{
		cwd:      "/home/tester/project",
		home:     "/home/tester",
		branch:   "main",
		stage:    "implement",
		model:    "deepseek/deepseek-chat",
		statuses: map[string]string{"run": "busy"},
	}
	rendered := footer.render(testLayout(40, 30), st)
	if lines := strings.Split(rendered, "\n"); len(lines) > 3 {
		t.Fatalf("footer lines = %d, want at most 3: %q", len(lines), stripped(rendered))
	}
	if !strings.Contains(stripped(rendered), "busy") {
		t.Fatalf("footer lost the status: %q", stripped(rendered))
	}
	assertFits(t, "footer-compact", rendered, 40)
}

func TestWorkingRuleFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	base := time.Unix(1700000000, 0)
	m.now = func() time.Time { return base }
	m.startPend = true
	m.workStart = base.Add(-125 * time.Second)
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "rule", m.rule(), size.W)
	}
}

func TestRuleFitsAtMinimumWidth(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.resize(styles.MinWidth)
	m.lay = testLayout(20, 20)
	m.now = func() time.Time { return time.Unix(1700000000, 0) }
	m.startPend = true
	m.workStart = m.now().Add(-59 * time.Second)
	assertFits(t, "rule-min", m.rule(), styles.MinWidth)
	assertFits(t, "plain-rule-min", m.plainRule(), styles.MinWidth)
}

func TestQueuedViewFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.pending = []pendingInput{
		{text: strings.Repeat("first queued prompt text ", 4), kind: pendingSteer},
		{text: "second queued prompt", kind: pendingFollow},
		{text: "third queued prompt", kind: pendingSteer},
	}
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "queued", m.queuedView(), size.W)
	}
	resizeApp(m, goldenSize{W: 40, H: 20})
	lines := strings.Split(m.queuedView(), "\n")
	if len(lines) != 3 {
		t.Fatalf("queued lines = %d, want 2 plus the overflow line", len(lines))
	}
	if !strings.Contains(stripped(lines[2]), "+1 more") {
		t.Fatalf("overflow line = %q", stripped(lines[2]))
	}
}

func TestWidgetViewFitsTheLayout(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.widgets["todo"] = []string{strings.Repeat("a long widget line ", 8), "short"}
	for _, size := range goldenSizes {
		resizeApp(m, size)
		assertFits(t, "widgets", m.widgetView(), size.W)
	}
}

func TestCompleterFitsTheLayout(t *testing.T) {
	c := newCompleter(commandList())
	c.update("/", 1)
	for _, size := range goldenSizes {
		out := c.view(testLayout(size.W, size.H), newStyles(), styles.CompleterMaxRows)
		assertFits(t, "completer", out, size.W)
	}
}

func TestHeaderHintsCollapseAtFortyColumns(t *testing.T) {
	full := common.Hints(120, " · ", "esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files", "ctrl+l model", "shift+tab effort", "ctrl+o tools")
	if !strings.Contains(full, "ctrl+o tools") {
		t.Fatalf("wide hints = %q", full)
	}
	narrow := common.Hints(40, " · ", "esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files", "ctrl+l model", "shift+tab effort", "ctrl+o tools")
	if got := common.VisualRows(narrow, 40); got != 1 {
		t.Fatalf("narrow hints rows = %d", got)
	}
	if strings.Contains(narrow, "ctrl+o tools") {
		t.Fatalf("narrow hints = %q, want collapsed hints", narrow)
	}
	if !strings.HasPrefix(narrow, "esc interrupt") {
		t.Fatalf("narrow hints = %q, want the first hint kept", narrow)
	}
}

func TestTranscriptRewrapsOnResize(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.tr.PushUser(strings.Repeat("wrap me across the viewport ", 6))
	m.resize(40)
	m.height = 20
	m.relayout()
	narrow := m.View().Content
	assertFits(t, "narrow-transcript", narrow, 40)
	m.resize(80)
	m.relayout()
	wide := m.View().Content
	assertFits(t, "wide-transcript", wide, 80)
	if narrow == wide {
		t.Fatal("the transcript did not re-wrap")
	}
}

func TestStatusVisibleAtSmallSizes(t *testing.T) {
	for _, size := range []goldenSize{{W: 40, H: 20}, {W: 50, H: 30}} {
		m, _, _ := newTestApp(t)
		m.resize(size.W)
		m.height = size.H
		m.statuses = map[string]string{"run": "busy with the parser rewrite"}
		m.relayout()
		if view := stripped(m.View().Content); !strings.Contains(view, "busy with the parser rewrite") {
			t.Fatalf("%dx%d view lost the status: %q", size.W, size.H, view)
		}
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
