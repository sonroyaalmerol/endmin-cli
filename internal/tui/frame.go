package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/anim"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

type frameLayout struct {
	width   int
	height  int
	frame   int
	printed int
}

func (l *frameLayout) fit(contentRows int) {
	if contentRows < 0 {
		contentRows = 0
	}
	if contentRows > l.height {
		contentRows = l.height
	}
	if contentRows > l.frame {
		l.frame = contentRows
	}
	if l.frame > l.height {
		l.frame = l.height
	}
}

func (l *frameLayout) consume(rows, contentRows int) {
	if rows < 0 {
		rows = 0
	}
	l.printed += rows
	l.frame -= rows
	if l.frame < contentRows {
		l.frame = contentRows
	}
	if l.frame < 0 {
		l.frame = 0
	}
	if l.frame > l.height {
		l.frame = l.height
	}
}

func (l *frameLayout) pad(content string) string {
	rows := common.VisualRows(content, l.width)
	padding := l.frame - rows
	if padding < 0 {
		padding = 0
	}
	return strings.Repeat("\n", padding) + content
}

func (l *frameLayout) resize(height int) {
	if height < 0 {
		height = 0
	}
	previous := l.height
	l.height = height
	if l.frame == 0 {
		l.frame = height
		return
	}
	if height > previous && l.printed < height {
		l.frame = height - l.printed
	}
	if l.frame > height {
		l.frame = height
	}
	if l.frame < 0 {
		l.frame = 0
	}
}

func (a *ui) header() string {
	lines := []string{
		a.st.Base.Accent.Render("endmin " + a.headerVersion()),
		a.st.Base.Dim.Render("esc interrupt · ctrl+c clear/exit · / commands · @ files · ctrl+l model · shift+tab effort · ctrl+o tools"),
	}
	if a.opts.Config != nil {
		driver := a.settingValue("driver")
		if driver == "" {
			driver = "default"
		}
		line := "driver " + driver
		if a.opts.AgentDir != "" {
			line += " · settings " + filepath.Join(a.opts.AgentDir, "settings.db")
		}
		lines = append(lines, a.st.Base.Dim.Render(line))
	}
	return strings.Join(lines, "\n")
}

func (a *ui) headerVersion() string {
	if a.opts.Version == "" {
		return "dev"
	}
	return a.opts.Version
}

func (a *ui) printed(text string) tea.Cmd {
	a.layout.consume(common.VisualRows(text, a.width), a.contentRows())
	return tea.Println(text)
}

func (a *ui) contentRows() int {
	return common.VisualRows(a.content(), a.width)
}
func (a *ui) resize(width int) {
	if width <= 0 {
		return
	}
	a.width = width
	a.layout.width = width
	a.ed.setSize(width)
}

func (a *ui) commitCmd() tea.Cmd {
	text, items := a.tr.CommitReady(a.width)
	if items == nil {
		return nil
	}
	if last := lastAssistantText(items); last != "" {
		a.lastAssistant = last
	}
	a.persistBlocks(items)
	if text == "" {
		return nil
	}
	a.committed = append(a.committed, text)
	return a.printed(text)
}

func (a *ui) view() string {
	content := a.content()
	a.layout.fit(common.VisualRows(content, a.width))
	return a.layout.pad(content)
}

func (a *ui) content() string {
	parts := make([]string, 0, 10)
	if widget := a.widgetView(); widget != "" {
		parts = append(parts, widget)
	}
	if queued := a.queuedView(); queued != "" {
		parts = append(parts, queued)
	}
	if top := a.overlay.Top(); top != nil {
		parts = append(parts, top.Render(a.width))
		if _, ok := top.(*dialog.Selector); !ok {
			if list := a.comp.view(a.width, a.st); list != "" {
				parts = append(parts, list)
			}
			parts = append(parts, a.rule())
			parts = append(parts, a.ed.view(a.st, a.effort))
			parts = append(parts, a.plainRule())
		}
	} else {
		if list := a.comp.view(a.width, a.st); list != "" {
			parts = append(parts, list)
		}
		parts = append(parts, a.rule())
		parts = append(parts, a.ed.view(a.st, a.effort))
		parts = append(parts, a.plainRule())
	}
	parts = append(parts, a.footerState().render(a.width, a.st))
	if live := a.liveView(a.height - rowsOf(parts, a.width)); live != "" {
		parts = append([]string{live}, parts...)
	}
	return strings.Join(parts, "\n")
}

func (a *ui) liveView(budget int) string {
	return a.tr.RenderLive(a.width, budget)
}

func rowsOf(parts []string, width int) int {
	rows := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		rows += common.VisualRows(part, width)
	}
	return rows
}

func (a *ui) plainRule() string {
	return a.st.Rule.Dim.Render(strings.Repeat("─", max(a.width, 1)))
}

func (a *ui) rule() string {
	if !a.working() {
		return a.plainRule()
	}
	now := a.currentTime()
	frame := anim.Frame(now)
	elapsed := int(now.Sub(a.workStart) / time.Second)
	if elapsed < 0 {
		elapsed = 0
	}
	label := fmt.Sprintf("Working… %ds", elapsed)
	if a.run != nil {
		label += " · esc to interrupt"
	}
	head := "── " + frame + " " + label + " "
	pad := max(a.width-ansi.StringWidth(head), 0)
	return a.st.Rule.Dim.Render("── ") + a.st.Rule.Accent.Render(frame) + a.st.Rule.Dim.Render(" "+label+" ") + a.st.Rule.Dim.Render(strings.Repeat("─", pad))
}

func (a *ui) queuedView() string {
	if len(a.pending) == 0 {
		return ""
	}
	lines := make([]string, 0, len(a.pending))
	for _, item := range a.pending {
		label := "queued"
		if item.kind == pendingFollow {
			label = "queued follow-up"
		}
		lines = append(lines, a.st.Base.Dim.Render("↳ "+label+": "+item.text))
	}
	return strings.Join(lines, "\n")
}

func (a *ui) widgetView() string {
	if len(a.widgets) == 0 {
		return ""
	}
	keys := make([]string, 0, len(a.widgets))
	for key := range a.widgets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, line := range a.widgets[key] {
			lines = append(lines, a.st.Base.Dim.Render(line))
		}
	}
	return strings.Join(lines, "\n")
}

func (a *ui) footerState() footerState {
	usage := a.usage
	return footerState{
		cwd:      a.opts.Cwd,
		home:     a.opts.Home,
		branch:   a.branch,
		stage:    a.stage,
		model:    a.model,
		primary:  a.primary,
		effort:   a.effort,
		driver:   a.driver,
		usage:    usage,
		statuses: a.statuses,
	}
}
