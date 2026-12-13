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
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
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
	lay := a.lay
	content := lay.Content()
	lines := []string{
		a.st.Base.Accent.Render(common.Fit("endmin "+a.headerVersion(), content)),
		a.st.Base.Dim.Render(common.Hints(content, " · ", "esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files", "ctrl+l model", "shift+tab effort", "ctrl+o tools")),
	}
	if a.opts.Config != nil {
		driver := a.settingValue("driver")
		if driver == "" {
			driver = "default"
		}
		line := "driver " + driver
		if !lay.Compact && a.opts.AgentDir != "" {
			line += " · settings " + filepath.Join(a.opts.AgentDir, "settings.db")
		}
		lines = append(lines, a.st.Base.Dim.Render(common.Fit(line, content)))
	}
	for i := range lines {
		lines[i] = common.Indent(lines[i], styles.Gutter)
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
	text = common.FitBlock(text, a.width)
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
	a.lay = common.NewLayout(width, a.height)
	a.ed.setSize(width, styles.EditorMaxRows)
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

func (a *ui) relayout() {
	a.lay = common.NewLayout(a.width, a.height)
	parts := a.chrome(0)
	level := 0
	for level = 1; level <= maxChromeLevel; level++ {
		if a.height-rowsOf(parts, a.width) >= styles.LiveMinRows {
			break
		}
		parts = a.chrome(level)
	}
	a.level = level
	a.viewH = max(styles.LiveMinRows, a.height-rowsOf(parts, a.width))
	editorRows := styles.EditorMaxRows
	if level >= 3 {
		editorRows = 1
	}
	a.ed.setSize(a.width, editorRows)
}

func (a *ui) content() string {
	parts := a.chrome(a.level)
	budget := max(styles.LiveMinRows, a.height-rowsOf(parts, a.width))
	if live := common.FitBlock(a.liveView(budget), a.width); live != "" {
		parts = append([]string{live}, parts...)
	}
	return strings.Join(parts, "\n")
}

const maxChromeLevel = 4

func (a *ui) chrome(level int) []string {
	parts := make([]string, 0, 10)
	if widget := common.FitBlock(a.widgetView(), a.width); widget != "" {
		parts = append(parts, widget)
	}
	queued := ""
	if level >= maxChromeLevel {
		queued = a.queuedSummary()
	} else {
		queued = a.queuedView()
	}
	if queued = common.FitBlock(queued, a.width); queued != "" {
		parts = append(parts, queued)
	}
	top := a.overlay.Top()
	if top != nil {
		parts = append(parts, common.FitBlock(top.Render(a.width), a.width))
		if _, ok := top.(*dialog.Selector); !ok {
			if list := common.FitBlock(a.completerView(level), a.width); list != "" {
				parts = append(parts, list)
			}
			parts = append(parts, a.rule(), common.FitBlock(a.ed.view(a.st, a.effort), a.width), a.plainRule())
		}
	} else {
		if list := common.FitBlock(a.completerView(level), a.width); list != "" {
			parts = append(parts, list)
		}
		parts = append(parts, a.rule(), common.FitBlock(a.ed.view(a.st, a.effort), a.width), a.plainRule())
	}
	lay := a.lay
	if level >= maxChromeLevel {
		lay.Short = true
	}
	parts = append(parts, common.FitBlock(a.footerState().render(lay, a.st), a.width))
	return parts
}

func (a *ui) completerView(level int) string {
	if level >= 2 || !a.comp.active() {
		return ""
	}
	rows := styles.CompleterMaxRows
	if level == 1 {
		rows = 1
	}
	return a.comp.view(a.lay, a.st, rows)
}

func (a *ui) queuedSummary() string {
	if len(a.pending) == 0 {
		return ""
	}
	line := fmt.Sprintf("↳ %d queued", len(a.pending))
	return common.Indent(a.st.Base.Dim.Render(common.Fit(line, a.lay.Content())), styles.Gutter)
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
	labels := []string{fmt.Sprintf("Working… %ds", elapsed)}
	if a.run != nil {
		labels = append([]string{fmt.Sprintf("Working… %ds · esc to interrupt", elapsed)}, labels...)
	}
	labels = append(labels, fmt.Sprintf("%ds", elapsed))
	chosen := ""
	for _, label := range labels {
		if ansi.StringWidth("── "+frame+" "+label+" ") <= a.width {
			chosen = label
			break
		}
	}
	labelPart := ""
	if chosen != "" {
		labelPart = " " + chosen
	}
	pad := max(a.width-ansi.StringWidth("── "+frame+labelPart)-1, 0)
	return a.st.Rule.Dim.Render("── ") + a.st.Rule.Accent.Render(frame) + a.st.Rule.Dim.Render(labelPart+" ") + a.st.Rule.Dim.Render(strings.Repeat("─", pad))
}

func (a *ui) queuedView() string {
	if len(a.pending) == 0 {
		return ""
	}
	content := a.lay.Content()
	limit := len(a.pending)
	more := 0
	if a.lay.Short && len(a.pending) > 2 {
		limit = 2
		more = len(a.pending) - limit
	}
	lines := make([]string, 0, limit+1)
	for _, item := range a.pending[:limit] {
		label := "queued"
		if item.kind == pendingFollow {
			label = "queued follow-up"
		}
		line := a.st.Base.Dim.Render(common.Fit("↳ "+label+": "+item.text, content))
		lines = append(lines, common.Indent(line, styles.Gutter))
	}
	if more > 0 {
		lines = append(lines, common.Indent(a.st.Base.Dim.Render(fmt.Sprintf("↳ +%d more", more)), styles.Gutter))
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
	content := a.lay.Content()
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, line := range a.widgets[key] {
			lines = append(lines, common.Indent(a.st.Base.Dim.Render(common.Fit(line, content)), styles.Gutter))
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
