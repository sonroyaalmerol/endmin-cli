package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"path/filepath"
	"sort"
	"strings"
	"time"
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
		a.committed = append(a.committed, text)
	}
	a.trimTranscript()
	return nil
}

func (a *ui) view() string {
	rows, _, _ := a.tr.RenderView(a.width, a.viewportTop(), a.viewH)
	lines := WrapRows(rows, a.width)
	for len(lines) < a.viewH {
		lines = append(lines, "")
	}
	if len(lines) > a.viewH {
		lines = lines[:a.viewH]
	}
	if a.selecting && a.dragged {
		lines = a.highlightSelection(lines, a.viewportTop())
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

func (a *ui) plainRule() string {
	return a.st.Rule.Dim.Render(strings.Repeat("─", max(a.width, 1)))
}

func (a *ui) rule() string {
	frame := ""
	labels := make([]string, 0, 4)
	if a.working() {
		now := a.currentTime()
		frame = SpinnerFrame(now)
		elapsed := int(now.Sub(a.workStart) / time.Second)
		if elapsed < 0 {
			elapsed = 0
		}
		// A transition keeps the spinner alive between two turns: name the stage
		// the workflow waits for until the next turn takes the label over.
		status := "Working…"
		if a.transitioning && a.turns == 0 {
			status = "Transitioning…"
			if a.transitionLabel != "" {
				status = "Transitioning to " + a.transitionLabel + "…"
			}
		}
		status = fmt.Sprintf("%s %ds", status, elapsed)
		if a.run != nil {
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
		model:    a.model,
		primary:  a.primary,
		effort:   a.effort,
		usage:    usage,
		statuses: a.statuses,
	}
}

type footerState struct {
	cwd        string
	home       string
	branch     string
	stage      string
	model      string
	primary    string
	effort     string
	usage      *usageData
	statuses   map[string]string
	hideStatus bool
}

func (f footerState) render(lay Layout, st Styles) string {
	content := lay.Content()
	lines := make([]string, 0, 3)
	if lay.Short {
		lines = append(lines, f.shortLine(content, st))
	} else {
		lines = append(lines, f.cwdLine(lay.Compact, content, st))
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

func (f footerState) cwdLine(compact bool, width int, st Styles) string {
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
	if len(parts) == 0 {
		return context
	}
	return left + " " + context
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

func Fit(line string, width int) string {
	if width < 0 {
		width = 0
	}
	return ansi.Truncate(line, width, Ellipsis)
}

func FitBlock(block string, width int) string {
	if block == "" {
		return ""
	}
	lines := strings.Split(block, "\n")
	for i := range lines {
		lines[i] = Fit(lines[i], width)
	}
	return strings.Join(lines, "\n")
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
	pad := strings.Repeat(" ", n)
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		lines[i] = pad + line
	}
	return strings.Join(lines, "\n")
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
