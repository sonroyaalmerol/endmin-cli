package tui

import (
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func (a *ui) header() string {
	lay := a.lay
	content := lay.Content()
	lines := []string{
		a.st.Base.Accent.Render(Fit("endmin "+a.headerVersion(), content)),
		a.st.Base.Dim.Render(Hints(content, " · ", "esc interrupt", "ctrl+c clear/exit", "/ commands", "@ files", "ctrl+l model", "shift+tab effort", "ctrl+o tools")),
	}
	if a.opts.Config != nil {
		line := "settings " + filepath.Join(a.opts.AgentDir, "settings.db")
		if a.opts.AgentDir == "" {
			line = "settings"
		}
		lines = append(lines, a.st.Base.Dim.Render(Fit(line, content)))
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
	a.lay = NewLayout(a.width, a.height)
	a.tr.SetHeader(a.header())
	level := 0
	for level < maxChromeLevel {
		if a.height-rowsOf(a.chrome(level), a.width)-1 >= LiveMinRows {
			break
		}
		level++
	}
	a.level = level
	chromeRows := rowsOf(a.chrome(level), a.width)
	a.viewH = max(LiveMinRows, a.height-chromeRows-1)
	editorRows := EditorMaxRows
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
	a.lay = NewLayout(width, a.height)
}

func (a *ui) commitCmd() tea.Cmd {
	items := a.tr.Settle()
	if len(items) == 0 {
		return nil
	}
	if last := lastAssistantText(items); last != "" {
		a.lastAssistant = last
	}
	persisted := make([]ListItem, 0, len(items))
	for _, item := range items {
		if itemKind(item) == kindHeader {
			continue
		}
		persisted = append(persisted, item)
	}
	a.persistBlocks(persisted)
	if text := a.tr.RenderSettled(a.width); text != "" {
		// Only /export reads it, without the styling: kept plain.
		a.committed = append(a.committed, plainBlock(text))
	}
	a.trimTranscript()
	return nil
}

// view is the whole screen, written once into one buffer: the rows of the
// transcript in view, then the chrome.
func (a *ui) view() string {
	lines := a.tr.ViewRows(a.width, a.viewportTop(), a.viewH)
	if a.selecting && a.dragged {
		lines = a.highlightSelection(lines, a.viewportTop())
	}
	chrome := a.chrome(a.level)
	size := a.viewH + len(chrome) + 1
	for _, line := range lines {
		size += len(line)
	}
	for _, part := range chrome {
		size += len(part)
	}
	out := make([]byte, 0, size)
	for i := range a.viewH {
		if i > 0 {
			out = append(out, '\n')
		}
		if i < len(lines) {
			out = append(out, lines[i]...)
		}
	}
	out = append(out, '\n')
	for _, part := range chrome {
		out = append(out, '\n')
		out = append(out, part...)
	}
	return base.Own(out)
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

func (a *ui) toggleRow(row int) tea.Cmd {
	_, spans, _ := a.tr.RenderView(a.width, 0, 0)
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

func (a *ui) clearSelection() {
	a.selAnchor = cell{}
	a.selEnd = cell{}
	a.selecting = false
	a.dragged = false
}

func (a *ui) mousePress(mouse tea.Mouse) tea.Cmd {
	if mouse.Button != tea.MouseLeft || a.overlay.Top() != nil {
		return nil
	}
	if mouse.Y < 0 || mouse.Y >= a.viewH {
		return nil
	}
	at := cell{row: a.viewportTop() + mouse.Y, col: clamp(mouse.X, 0, max(a.width-1, 0))}
	a.selAnchor = at
	a.selEnd = at
	a.selecting = true
	a.dragged = false
	return nil
}

func (a *ui) mouseMotion(mouse tea.Mouse) tea.Cmd {
	if !a.selecting {
		return nil
	}
	y := clamp(mouse.Y, 0, max(a.viewH-1, 0))
	x := clamp(mouse.X, 0, max(a.width-1, 0))
	a.selEnd = cell{row: a.viewportTop() + y, col: x}
	if a.selEnd != a.selAnchor {
		a.dragged = true
	}
	return nil
}

func (a *ui) mouseRelease(mouse tea.Mouse) tea.Cmd {
	if !a.selecting {
		return nil
	}
	wasDragged := a.dragged
	anchor := a.selAnchor
	end := a.selEnd
	a.clearSelection()
	if !wasDragged {
		return a.toggleRow(anchor.row)
	}
	return a.copySelection(anchor, end)
}

func (a *ui) copySelection(anchor, end cell) tea.Cmd {
	start, stop := anchor, end
	if stop.row < start.row || (stop.row == start.row && stop.col < start.col) {
		start, stop = stop, start
	}
	_, _, total := a.tr.RenderView(a.width, 0, 0)
	if total == 0 {
		return nil
	}
	start.row = clamp(start.row, 0, total-1)
	stop.row = clamp(stop.row, 0, total-1)
	start.col = max(start.col, 0)
	stop.col = max(stop.col, 0)
	if start.row > stop.row {
		return nil
	}
	raw, _, _ := a.tr.RenderView(a.width, start.row, stop.row-start.row+1)
	if raw == "" {
		return nil
	}
	rows := strings.Split(raw, "\n")
	lines := make([]string, 0, len(rows))
	for offset, row := range rows {
		from, to := 0, max(a.width-1, 0)
		switch {
		case start.row == stop.row:
			from, to = start.col, stop.col
		case offset == 0:
			from, to = start.col, max(a.width-1, 0)
		case offset == len(rows)-1:
			from, to = 0, stop.col
		}
		lines = append(lines, strings.TrimRight(sliceColumns(ansi.Strip(row), from, to), " "))
	}
	text := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if text == "" {
		return nil
	}
	return tea.SetClipboard(text)
}

// sliceColumns returns the display-width column span [from, to] of text.
func sliceColumns(text string, from, to int) string {
	if to < from || to < 0 {
		return ""
	}
	from = max(from, 0)
	out := make([]rune, 0, len(text))
	col := 0
	for _, r := range text {
		width := ansi.StringWidth(string(r))
		next := col + width
		if next > from && col <= to {
			out = append(out, r)
		}
		col = next
		if col > to {
			break
		}
	}
	return string(out)
}

var selectionStyle = lipgloss.NewStyle().Reverse(true)

// highlightSelection reverses the selected column span on each visible row.
func (a *ui) highlightSelection(lines []string, top int) []string {
	start, stop := a.selAnchor, a.selEnd
	if stop.row < start.row || (stop.row == start.row && stop.col < start.col) {
		start, stop = stop, start
	}
	out := make([]string, len(lines))
	copy(out, lines)
	for i := range out {
		row := top + i
		if row < start.row || row > stop.row {
			continue
		}
		from, to := 0, max(a.width-1, 0)
		switch {
		case start.row == stop.row:
			from, to = start.col, stop.col
		case row == start.row:
			from, to = start.col, max(a.width-1, 0)
		case row == stop.row:
			from, to = 0, stop.col
		}
		out[i] = highlightSpan(out[i], from, to)
	}
	return out
}

func highlightSpan(line string, from, to int) string {
	width := ansi.StringWidth(line)
	if width == 0 {
		return line
	}
	from = clamp(from, 0, width-1)
	to = clamp(to, 0, width-1)
	if to < from {
		return line
	}
	left := ansi.Cut(line, 0, from)
	mid := ansi.Cut(line, from, to+1)
	right := ansi.Cut(line, to+1, width)
	if mid == "" {
		return line
	}
	rendered := selectionStyle.Render(mid)
	return left + rendered + right
}

func (a *ui) trimTranscript() {
	if len(a.committed) > savedBlockLimit {
		a.committed = append([]string(nil), a.committed[len(a.committed)-savedBlockLimit:]...)
	}
	measure := !a.follow && a.width > 0
	oldTotal := 0
	if measure {
		_, _, oldTotal = a.tr.RenderView(a.width, 0, 0)
	}
	dropped := a.tr.Trim(savedBlockLimit)
	if dropped == 0 {
		return
	}
	a.clearSelection()
	if measure {
		_, _, newTotal := a.tr.RenderView(a.width, 0, 0)
		a.top = max(a.top-(oldTotal-newTotal), 0)
		a.total = newTotal
	}
}

func clamp(value, low, high int) int {
	if high < low {
		return low
	}
	return min(max(value, low), high)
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
	if widget := FitBlock(a.widgetView(), a.width); widget != "" {
		parts = append(parts, widget)
	}
	queued := ""
	if level >= maxChromeLevel {
		queued = a.queuedSummary()
	} else {
		queued = a.queuedView()
	}
	if queued = FitBlock(queued, a.width); queued != "" {
		parts = append(parts, queued)
	}
	top := a.overlay.Top()
	if top != nil {
		parts = append(parts, FitBlock(top.Render(a.width), a.width))
		if _, ok := top.(*Selector); !ok {
			if list := FitBlock(a.completerView(level), a.width); list != "" {
				parts = append(parts, list)
			}
			parts = append(parts, a.rule(), FitBlock(a.ed.view(a.st, a.effort), a.width), a.plainRule())
		}
	} else {
		if list := FitBlock(a.completerView(level), a.width); list != "" {
			parts = append(parts, list)
		}
		parts = append(parts, a.rule(), FitBlock(a.ed.view(a.st, a.effort), a.width), a.plainRule())
	}
	lay := a.lay
	if level >= maxChromeLevel {
		lay.Short = true
	}
	footer := a.footerState()
	footer.hideStatus = level >= maxChromeLevel
	parts = append(parts, FitBlock(footer.render(lay, a.st), a.width))
	return parts
}

func (a *ui) completerView(level int) string {
	if level >= 2 || !a.comp.active() {
		return ""
	}
	rows := CompleterMaxRows
	if level == 1 {
		rows = 1
	}
	return a.comp.view(a.lay, a.st, rows)
}

func queuedCounts(items []pendingInput) (int, int) {
	steering := 0
	followUp := 0
	for _, item := range items {
		if item.kind == pendingSteer {
			steering++
			continue
		}
		followUp++
	}
	return steering, followUp
}

func orderedPending(items []pendingInput) []pendingInput {
	ordered := make([]pendingInput, 0, len(items))
	for _, item := range items {
		if item.kind == pendingSteer {
			ordered = append(ordered, item)
		}
	}
	for _, item := range items {
		if item.kind != pendingSteer {
			ordered = append(ordered, item)
		}
	}
	return ordered
}

func (a *ui) queuedSummary() string {
	if len(a.pending) == 0 {
		return ""
	}
	line := fmt.Sprintf("↳ %d queued", len(a.pending))
	steering, followUp := queuedCounts(a.pending)
	if steering > 0 {
		line += fmt.Sprintf(" · %d steering", steering)
	}
	if followUp > 0 {
		line += fmt.Sprintf(" · %d follow-up", followUp)
	}
	return Indent(a.st.Base.Dim.Render(Fit(line, a.lay.Content())), Gutter)
}

func rowsOf(parts []string, width int) int {
	rows := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		rows += VisualRows(part, width)
	}
	return rows
}

// plainRule is the same for a width, so it is drawn once per width.
func (a *ui) plainRule() string {
	if a.ruleWidth != a.width || a.ruleText == "" {
		a.ruleText, a.ruleWidth = a.st.Rule.Dim.Render(strings.Repeat("─", max(a.width, 1))), a.width
	}
	return a.ruleText
}

func (a *ui) rule() string {
	frame := ""
	labels := make([]string, 0, 4)
	if a.working() {
		now := a.currentTime()
		activity := a.activity()
		frame = SpinnerFrame(now)
		elapsed := max(int(now.Sub(a.workStart)/time.Second), 0)
		// A transition is the gap between two turns: name the stage the
		// workflow waits for until the next turn takes the label over.
		status := "Working…"
		if a.transitioning && a.turns == 0 {
			status = "Transitioning…"
			if a.transitionLabel != "" {
				status = "Transitioning to " + a.transitionLabel + "…"
			}
		}
		status = fmt.Sprintf("%s %ds", status, elapsed)
		// The spinner turns only while there are signs of life.
		switch quiet := activity.Quiet(now); {
		case activity.WaitingForUser:
			frame, status = quietFrame, fmt.Sprintf("Waiting for your answer %ds", elapsed)
		case quiet >= quietAfter:
			frame, status = quietFrame, fmt.Sprintf("Quiet for %ds", int(quiet/time.Second))
			if activity.Doing == "" {
				activity.Doing = "waiting for the model"
			}
		}
		if a.run != nil {
			if activity.Doing != "" {
				labels = append(labels, status+" · "+activity.Doing+" · esc to interrupt", status+" · "+activity.Doing)
			}
			labels = append(labels, status+" · esc to interrupt")
		}
		labels = append(labels, status, fmt.Sprintf("%ds", elapsed))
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
	items := orderedPending(a.pending)
	limit := len(items)
	more := 0
	if a.lay.Short && len(items) > 2 {
		limit = 2
		more = len(items) - limit
	}
	lines := make([]string, 0, limit+1)
	for _, item := range items[:limit] {
		label := "Steering"
		if item.kind == pendingFollow {
			label = "Follow-up"
		}
		line := a.st.Base.Dim.Render(Fit("↳ "+label+": "+item.text, content))
		lines = append(lines, Indent(line, Gutter))
	}
	if more > 0 {
		lines = append(lines, Indent(a.st.Base.Dim.Render(fmt.Sprintf("↳ +%d more", more)), Gutter))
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
			lines = append(lines, Indent(a.st.Base.Dim.Render(Fit(line, content)), Gutter))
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
		workflow: a.workflow,
		model:    a.model,
		primary:  a.primary,
		effort:   a.effort,
		usage:    usage,
		now:      a.currentTime(),
		cache:    a.cacheExpiry,
		quota:    a.quota,
		statuses: a.statuses,
	}
}

type footerState struct {
	cwd        string
	home       string
	branch     string
	stage      string
	workflow   string
	model      string
	primary    string
	effort     string
	usage      *usageData
	now        time.Time
	cache      time.Time
	quota      []core.Quota
	statuses   map[string]string
	hideStatus bool
}

func (f footerState) render(lay Layout, st Styles) string {
	content := lay.Content()
	lines := make([]string, 0, 3)
	if lay.Short {
		lines = append(lines, f.shortLine(content, st))
	} else {
		// Quota sits right of the cwd, which has the spare room; on a width
		// too narrow for both the cwd wins.
		quota := f.quotaText(st)
		cwdWidth := content - ansi.StringWidth(quota) - ColumnGap
		if quota == "" || cwdWidth < minCwdColumns {
			quota, cwdWidth = "", content
		}
		lines = append(lines, Columns(f.cwdLine(lay.Compact, cwdWidth, st), quota, content))
		if stats := f.statsLine(lay.Compact, content, st); stats != "" {
			lines = append(lines, stats)
		}
	}
	if !f.hideStatus {
		if status := f.statusLine(content, st); status != "" {
			lines = append(lines, status)
		}
	}
	for i := range lines {
		lines[i] = Indent(Fit(lines[i], content), Gutter)
	}
	return strings.Join(lines, "\n")
}

// cwdLine leads with the workflow type, which stays when the width is too
// small for the rest.
func (f footerState) cwdLine(compact bool, width int, st Styles) string {
	badge := f.workflowBadge(st)
	if badge == "" {
		return f.placeLine(compact, width, st)
	}
	rest := width - ansi.StringWidth(badge) - ColumnGap
	if rest < 1 {
		return Fit(badge, width)
	}
	return badge + strings.Repeat(" ", ColumnGap) + f.placeLine(compact, rest, st)
}

func (f footerState) placeLine(compact bool, width int, st Styles) string {
	short := ShortenHome(f.cwd, f.home)
	withBranch := short
	if f.branch != "" {
		withBranch += " (" + f.branch + ")"
	}
	full := withBranch
	if f.stage != "" {
		full += " • " + f.stage
	}
	if compact {
		return st.Footer.Cwd.Render(FirstFit(width, full, withBranch, short, filepath.Base(f.cwd)))
	}
	return st.Footer.Cwd.Render(Fit(full, width))
}

func (f footerState) shortLine(width int, st Styles) string {
	left := st.Footer.Cwd.Render(ShortenHome(f.cwd, f.home))
	if badge := f.workflowBadge(st); badge != "" {
		left = badge + strings.Repeat(" ", ColumnGap) + left
	}
	right := f.modelLabel()
	text, style := f.context(st)
	if text != "" {
		if right == "" {
			right = style.Render(text)
		} else {
			right += " " + style.Render(text)
		}
	}
	return Columns(left, right, width)
}

func (f footerState) statsLine(compact bool, width int, st Styles) string {
	left := f.statsLeft(st)
	right := f.modelLabel()
	if !compact && f.primary != "" && f.model != "" && f.model != f.primary {
		right = "stage " + right
	}
	if f.effort != "" {
		if right == "" {
			right = f.effort
		} else {
			right += " • " + f.effort
		}
	}
	if right == "" {
		return Fit(left, width)
	}
	return Columns(left, st.Footer.Stats.Render(right), width)
}

func (f footerState) modelLabel() string {
	return ProviderModelLabel(f.model)
}

func (f footerState) statsLeft(st Styles) string {
	parts := make([]string, 0, 2)
	if f.usage != nil && f.usage.Meta != nil {
		if f.usage.Meta.PromptTokens > 0 {
			parts = append(parts, "↑"+FormatTokens(int(f.usage.Meta.PromptTokens)))
		}
		if f.usage.Meta.CompletionTokens > 0 {
			parts = append(parts, "↓"+FormatTokens(int(f.usage.Meta.CompletionTokens)))
		}
	}
	left := st.Footer.Stats.Render(strings.Join(parts, " "))
	text, style := f.context(st)
	context := style.Render(text)
	if len(parts) > 0 {
		context = left + " " + context
	}
	if f.cacheCold() {
		context += " " + st.Footer.Warning.Render(cacheColdLabel)
	}
	return context
}

func (f footerState) context(st Styles) (string, lipgloss.Style) {
	if f.usage == nil || f.usage.Size <= 0 {
		return "0%", st.Footer.Stats
	}
	percent := f.usage.Used * 100 / f.usage.Size
	text := fmt.Sprintf("%d%%/%s", percent, FormatTokens(int(f.usage.Size)))
	switch {
	case f.usage.Used*100 > 90*f.usage.Size:
		return text, st.Footer.Error
	case f.usage.Used*100 > 70*f.usage.Size:
		return text, st.Footer.Warning
	default:
		return text, st.Footer.Context
	}
}

func (f footerState) statusLine(width int, st Styles) string {
	if len(f.statuses) == 0 {
		return ""
	}
	keys := make([]string, 0, len(f.statuses))
	for key := range f.statuses {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	texts := make([]string, 0, len(keys))
	for _, key := range keys {
		text := strings.TrimSpace(f.statuses[key])
		if text == "" {
			continue
		}
		texts = append(texts, text)
	}
	if len(texts) == 0 {
		return ""
	}
	return Fit(st.Footer.Status.Render(strings.Join(texts, " ")), width)
}

type Layout struct {
	Width   int
	Height  int
	Compact bool
	Short   bool
}

func NewLayout(width, height int) Layout {
	w := WidthOr(width)
	if w < MinWidth {
		w = MinWidth
	}
	if height < 0 {
		height = 0
	}
	return Layout{Width: w, Height: height, Compact: w < CompactWidth, Short: height < ShortHeight}
}

func (l Layout) Content() int {
	return ContentWidth(l.Width)
}

func WidthOr(width int) int {
	if width <= 0 {
		return DefaultWidth
	}
	return width
}

func ContentWidth(width int) int {
	return max(1, WidthOr(width)-2*Gutter)
}

func InnerWidth(total int, st lipgloss.Style) int {
	return max(1, total-st.GetHorizontalFrameSize())
}

// Fit cuts line to width cells with an ellipsis; a line that fits comes
// back as it is.
func Fit(line string, width int) string {
	if width < 0 {
		width = 0
	}
	if ansi.StringWidth(line) <= width {
		return line
	}
	return ansi.Truncate(line, width, Ellipsis)
}

// FitBlock fits every line of block to width. A block whose lines all fit,
// the usual case, comes back as it is.
func FitBlock(block string, width int) string {
	if block == "" {
		return ""
	}
	var out []byte
	start := 0
	for rest := block; ; {
		line, more, found := strings.Cut(rest, "\n")
		if ansi.StringWidth(line) > max(width, 0) {
			if out == nil {
				out = make([]byte, 0, len(block))
			}
			offset := len(block) - len(rest)
			out = append(out, block[start:offset]...)
			out = append(out, Fit(line, width)...)
			start = offset + len(line)
		}
		if !found {
			break
		}
		rest = more
	}
	if out == nil {
		return block
	}
	return base.Own(append(out, block[start:]...))
}

func Clip(line string, width int) string {
	if width < 0 {
		width = 0
	}
	return ansi.Truncate(line, width, "")
}

func Indent(block string, n int) string {
	if n <= 0 || block == "" {
		return block
	}
	// One allocation: every line that is not empty gets n spaces.
	lines := strings.Count(block, "\n") + 1
	out := make([]byte, 0, len(block)+lines*n)
	for rest := block; ; {
		line, more, found := strings.Cut(rest, "\n")
		if line != "" {
			for range n {
				out = append(out, ' ')
			}
			out = append(out, line...)
		}
		if !found {
			return base.Own(out)
		}
		out = append(out, '\n')
		rest = more
	}
}

func Hang(prefix, text string, width int) string {
	width = WidthOr(width)
	pad := ansi.StringWidth(prefix)
	if pad == 0 {
		return FitBlock(text, width)
	}
	rows := WrapRows(text, max(width-pad, 1))
	hang := strings.Repeat(" ", pad)
	out := make([]string, 0, len(rows))
	for i, row := range rows {
		switch {
		case i == 0:
			out = append(out, prefix+row)
		case row == "":
			out = append(out, "")
		default:
			out = append(out, hang+row)
		}
	}
	return strings.Join(out, "\n")
}

func FirstFit(width int, candidates ...string) string {
	for _, candidate := range candidates {
		if ansi.StringWidth(candidate) <= width {
			return candidate
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	return Fit(candidates[len(candidates)-1], width)
}

func Hints(width int, sep string, hints ...string) string {
	out := ""
	for _, hint := range hints {
		if hint == "" {
			continue
		}
		next := hint
		if out != "" {
			next = out + sep + hint
		}
		if ansi.StringWidth(next) > width {
			if out == "" {
				return Fit(hint, width)
			}
			return out
		}
		out = next
	}
	return out
}

func Columns(left, right string, width int) string {
	width = WidthOr(width)
	if right == "" {
		return Fit(left, width)
	}
	rightWidth := ansi.StringWidth(right)
	if ansi.StringWidth(left)+ColumnGap+rightWidth > width {
		if rightWidth >= width-ColumnGap {
			return Fit(right, width)
		}
		left = Fit(left, max(width-rightWidth-ColumnGap, 0))
	}
	if left == "" {
		return right
	}
	padding := width - ansi.StringWidth(left) - rightWidth
	if padding < ColumnGap {
		padding = ColumnGap
	}
	return left + strings.Repeat(" ", padding) + right
}

// quotaMsg carries a quota report; explicit marks a /usage request, which
// says so when there is nothing to show.
type quotaMsg struct {
	key      string
	quota    []core.Quota
	err      error
	explicit bool
}

// quotaModels are the models whose plan quota the footer shows: the primary
// and the model the latest worker ran on.
func (a *ui) quotaModels() []string {
	primary := a.primary
	if primary == "" {
		primary = a.model
	}
	models := make([]string, 0, 2)
	for _, model := range []string{primary, a.workerModel} {
		if model != "" && !slices.Contains(models, model) {
			models = append(models, model)
		}
	}
	return models
}

// refreshQuota asks for quota when the models changed, when due (after a
// turn spent some), or when the user asked; fresh bypasses the cache.
func (a *ui) refreshQuota(due, explicit bool) tea.Cmd {
	models := a.quotaModels()
	key := strings.Join(models, ",")
	if key == a.quotaKey && !due && !explicit {
		return nil
	}
	a.quotaKey = key
	if len(models) == 0 || a.opts.Backend == nil {
		if explicit {
			a.notice("info", "no model selected yet")
		}
		return nil
	}
	backend, ctx := a.opts.Backend, a.ctx
	return func() tea.Msg {
		quota, err := backend.Quota(ctx, models, explicit)
		return quotaMsg{key: key, quota: quota, err: err, explicit: explicit}
	}
}

func (a *ui) applyQuota(msg quotaMsg) {
	if msg.key == a.quotaKey {
		a.quota = msg.quota
		a.warnQuota(time.Now())
	}
	if !msg.explicit {
		return
	}
	switch {
	case msg.err != nil:
		a.notice("warning", "usage: "+msg.err.Error())
	case len(msg.quota) == 0:
		a.notice("info", "usage: these models' providers report no plan quota")
	}
}

// quotaWindowRank orders windows shortest first, unknown ones last.
func quotaWindowRank(window string) int {
	if rank := slices.Index([]string{"5h", "session", "weekly", "monthly"}, window); rank >= 0 {
		return rank
	}
	return 4
}

// minCwdColumns is the narrowest cwd the footer keeps next to the quota.
const minCwdColumns = 20

// quotaWarnLevels are the shares used at which a limit is announced once:
// approaching, close, and reached.
var quotaWarnLevels = []int{75, 90, 100}

// warnQuota posts a notice the first time a limit passes each warn level,
// naming the pool and when it resets. A limit that drops back below a level,
// because its window reset, is armed for that level again.
func (a *ui) warnQuota(now time.Time) {
	if a.quotaWarned == nil {
		a.quotaWarned = map[string]int{}
	}
	seen := map[string]bool{}
	for _, quota := range a.quota {
		for _, bucket := range quota.Buckets {
			key := quota.Group + "\x00" + bucket.Window
			if seen[key] {
				continue
			}
			seen[key] = true
			used := quotaUsed(bucket)
			level := 0
			for _, threshold := range quotaWarnLevels {
				if used >= threshold {
					level = threshold
				}
			}
			if level <= a.quotaWarned[key] {
				a.quotaWarned[key] = level
				continue
			}
			a.quotaWarned[key] = level
			a.notice(quotaNoticeLevel(level), quotaWarning(quota, bucket, used, now))
		}
	}
}

func quotaUsed(bucket agent.QuotaBucket) int {
	return int(math.Round((1 - bucket.Remaining) * 100))
}

func quotaNoticeLevel(level int) string {
	if level >= 100 {
		return "error"
	}
	return "warning"
}

// quotaWarning reads like "Approaching the 5h usage limit for antigravity
// Gemini Models (91% used) · resets 5:03am".
func quotaWarning(quota core.Quota, bucket agent.QuotaBucket, used int, now time.Time) string {
	window := bucket.Window
	if short, ok := quotaWindowLabels[window]; ok && short != "wk" && short != "mo" {
		window = short
	}
	pool := strings.Replace(quota.Group, "/", " ", 1)
	text := fmt.Sprintf("Approaching the %s usage limit for %s (%d%% used)", window, pool, used)
	if used >= 100 {
		text = fmt.Sprintf("%s usage limit reached for %s", strings.ToUpper(window[:1])+window[1:], pool)
	}
	if !bucket.Reset.IsZero() {
		text += " · resets " + quotaResetTime(bucket.Reset, now)
	}
	return text
}

// quotaResetTime names a reset in local time: the clock time today, the
// weekday within a week, the date beyond.
func quotaResetTime(reset, now time.Time) string {
	reset = reset.In(now.Location())
	switch {
	case reset.YearDay() == now.YearDay() && reset.Year() == now.Year():
		return reset.Format("3:04pm")
	case reset.Sub(now) < 7*24*time.Hour:
		return reset.Format("Mon 3:04pm")
	default:
		return reset.Format("Jan 2 3:04pm")
	}
}

// quotaWindowLabels shortens bucket windows for the footer.
var quotaWindowLabels = map[string]string{"session": "5h", "weekly": "wk", "monthly": "mo"}

// quotaText renders the share of each plan limit used, primary first; a
// worker drawing from another pool gets its own labelled segment.
func (f footerState) quotaText(st Styles) string {
	if len(f.quota) == 0 {
		return ""
	}
	groups := make([]core.Quota, 0, len(f.quota))
	for _, quota := range f.quota {
		if !slices.ContainsFunc(groups, func(seen core.Quota) bool { return seen.Group == quota.Group }) {
			groups = append(groups, quota)
		}
	}
	segments := make([]string, 0, len(groups))
	for _, quota := range groups {
		parts := make([]string, 0, len(quota.Buckets)+1)
		if len(groups) > 1 {
			_, id, _ := strings.Cut(quota.Model, "/")
			parts = append(parts, st.Footer.Stats.Render(id))
		}
		buckets := slices.Clone(quota.Buckets)
		slices.SortStableFunc(buckets, func(a, b agent.QuotaBucket) int {
			return quotaWindowRank(a.Window) - quotaWindowRank(b.Window)
		})
		for _, bucket := range buckets {
			label := bucket.Window
			if short, ok := quotaWindowLabels[label]; ok {
				label = short
			}
			used := quotaUsed(bucket)
			style := st.Footer.Stats
			switch {
			case used >= 90:
				style = st.Footer.Error
			case used >= 70:
				style = st.Footer.Warning
			}
			parts = append(parts, style.Render(fmt.Sprintf("%s %d%%", label, used)))
		}
		segments = append(segments, strings.Join(parts, " "))
	}
	return strings.Join(segments, st.Footer.Stats.Render(" │ "))
}
