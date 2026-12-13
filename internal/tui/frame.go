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
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/list"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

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
	return strings.Join(lines, "\n")
}

func (a *ui) headerVersion() string {
	if a.opts.Version == "" {
		return "dev"
	}
	return a.opts.Version
}

func (a *ui) relayout() {
	a.lay = common.NewLayout(a.width, a.height)
	a.tr.SetHeader(a.header())
	level := 0
	for level < maxChromeLevel {
		if a.height-rowsOf(a.chrome(level), a.width)-1 >= styles.LiveMinRows {
			break
		}
		level++
	}
	a.level = level
	chromeRows := rowsOf(a.chrome(level), a.width)
	a.viewH = max(styles.LiveMinRows, a.height-chromeRows-1)
	editorRows := styles.EditorMaxRows
	if level >= 3 {
		editorRows = 1
	}
	a.ed.setSize(a.width, editorRows)
	_, _, total := a.tr.RenderView(a.width, 0, 0)
	a.total = total
	maxTop := max(total-a.viewH, 0)
	if a.follow {
		a.top = maxTop
	}
	if a.top > maxTop {
		a.top = maxTop
	}
	if a.top < 0 {
		a.top = 0
	}
}

func (a *ui) resize(width int) {
	if width <= 0 {
		return
	}
	a.width = width
	a.lay = common.NewLayout(width, a.height)
}

func (a *ui) commitCmd() tea.Cmd {
	items := a.tr.Settle()
	if len(items) == 0 {
		return nil
	}
	if last := lastAssistantText(items); last != "" {
		a.lastAssistant = last
	}
	persisted := make([]list.Item, 0, len(items))
	for _, item := range items {
		if itemKind(item) == kindHeader {
			continue
		}
		persisted = append(persisted, item)
	}
	a.persistBlocks(persisted)
	if text := a.tr.RenderSettled(a.width); text != "" {
		a.committed = append(a.committed, text)
	}
	return nil
}

func (a *ui) view() string {
	rows, _, _ := a.tr.RenderView(a.width, a.viewportTop(), a.viewH)
	lines := common.WrapRows(rows, a.width)
	for len(lines) < a.viewH {
		lines = append(lines, "")
	}
	if len(lines) > a.viewH {
		lines = lines[:a.viewH]
	}
	parts := append([]string{strings.Join(lines, "\n"), ""}, a.chrome(a.level)...)
	return strings.Join(parts, "\n")
}

func (a *ui) content() string {
	return a.view()
}

func (a *ui) pageStep() int {
	return max(a.viewH-2, 1)
}

func (a *ui) viewportTop() int {
	if a.follow {
		return max(a.total-a.viewH, 0)
	}
	return a.top
}

func (a *ui) click(mouse tea.Mouse) tea.Cmd {
	if mouse.Button != tea.MouseLeft || a.overlay.Top() != nil {
		return nil
	}
	if mouse.Y < 0 || mouse.Y >= a.viewH {
		return nil
	}
	_, spans, _ := a.tr.RenderView(a.width, 0, 0)
	row := a.viewportTop() + mouse.Y
	for _, span := range spans {
		if row < span.Start || row >= span.End {
			continue
		}
		if a.tr.Toggle(span.Index) {
			return a.ensureAnim()
		}
		return nil
	}
	return nil
}

func (a *ui) wheel(mouse tea.Mouse) tea.Cmd {
	switch mouse.Button {
	case tea.MouseWheelUp:
		a.scrollBy(-mouseScrollRows)
	case tea.MouseWheelDown:
		a.scrollBy(mouseScrollRows)
	}
	return nil
}

func (a *ui) scrollBy(delta int) {
	maxTop := max(a.total-a.viewH, 0)
	a.top += delta
	if a.top > maxTop {
		a.top = maxTop
	}
	if a.top < 0 {
		a.top = 0
	}
	a.follow = a.top >= maxTop
}

const (
	maxChromeLevel  = 4
	mouseScrollRows = 3
)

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
	footer := a.footerState()
	footer.hideStatus = level >= maxChromeLevel
	parts = append(parts, common.FitBlock(footer.render(lay, a.st), a.width))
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
	frame := ""
	labels := make([]string, 0, 4)
	if a.working() {
		now := a.currentTime()
		frame = anim.Frame(now)
		elapsed := int(now.Sub(a.workStart) / time.Second)
		if elapsed < 0 {
			elapsed = 0
		}
		labels = append(labels, fmt.Sprintf("Working… %ds", elapsed))
		if a.run != nil {
			labels = append([]string{fmt.Sprintf("Working… %ds · esc to interrupt", elapsed)}, labels...)
		}
		labels = append(labels, fmt.Sprintf("%ds", elapsed))
	}
	if !a.follow {
		labels = append(labels, "↓ more")
	}
	chosen := ""
	for _, label := range labels {
		if ansi.StringWidth("── "+frame+" "+label+" ") <= a.width {
			chosen = label
			break
		}
	}
	if frame == "" && chosen == "" {
		return a.plainRule()
	}
	labelPart := ""
	if chosen != "" {
		labelPart = " " + chosen
	}
	pad := max(a.width-ansi.StringWidth("── "+frame+labelPart)-1, 0)
	accent := a.st.Rule.Accent.Render(frame)
	if frame == "" {
		accent = ""
	}
	return a.st.Rule.Dim.Render("── ") + accent + a.st.Rule.Dim.Render(labelPart+" ") + a.st.Rule.Dim.Render(strings.Repeat("─", pad))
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
