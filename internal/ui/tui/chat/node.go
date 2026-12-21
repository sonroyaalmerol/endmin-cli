package chat

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	dialogpkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/dialog"
	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	toolConnector = "  ⎿  "
	unfoldedRows  = 200
)

func (c *Common) toneStyle(tone view.Tone) lipgloss.Style {
	st := c.Styles.Base
	switch tone {
	case view.Dim:
		return st.Dim
	case view.Muted:
		return st.Muted
	case view.Strong:
		return st.Text.Bold(true)
	case view.Accent:
		return st.Accent
	case view.Success:
		return st.Success
	case view.Warning:
		return st.Warning
	case view.Error:
		return st.Error
	}
	return st.Text
}

func NewItem(c *Common, md *Markdown, node view.Node, folds map[string]bool) ListItem {
	switch {
	case node.Kind == view.Markdown:
		item := NewAssistantItem(c, md)
		item.id = node.ID
		item.Append(node.Text)
		return item
	case node.Kind == view.Message:
		item := NewUserItem(c, md, node.Text)
		item.id = node.ID
		return item
	case node.Kind == view.Notice:
		item := NewNoticeItem(c, md, string(node.Tone), node.Text, "")
		item.id = node.ID
		return item
	case node.Kind == view.Block && node.Text != "" && len(node.Children) == 0 && node.State == view.Still:
		item := NewThinkingItem(c, md)
		item.id, item.class = node.ID, node.Class
		item.Append(node.Text)
		item.SetHidden(foldedBy(node, folds))
		return item
	}
	item := &NodeItem{Base: NewBase(c, md)}
	item.id = node.ID
	item.folded = foldedBy(node, folds)
	item.Set(node)
	return item
}

func foldedBy(node view.Node, folds map[string]bool) bool {
	if folded, ok := folds[node.Class]; ok {
		return folded
	}
	return node.Folded
}

const Stack view.Kind = "stack"

type NodeItem struct {
	Base
	node   view.Node
	folded bool
	now    time.Time
	kept   map[string]keptRows
}

type keptRows struct {
	width int
	from  view.Node
	rows  []string
}

func (i *NodeItem) Set(node view.Node) {
	i.node = node
	i.SetFinal(node.State != view.Running)
	i.Bump()
}

func (i *NodeItem) Text() string      { return i.node.Text }
func (i *NodeItem) CanFinalize() bool { return i.node.State != view.Running }
func (i *NodeItem) Spinning() bool    { return i.node.State == view.Running }

func (i *NodeItem) Advance(now time.Time) {
	i.now = now
	i.Bump()
}

func (i *NodeItem) SetFolded(folded bool) {
	if i.node.Fold && i.folded != folded {
		i.folded = folded
		i.Bump()
	}
}

func (i *NodeItem) Toggle() bool {
	if !i.node.Fold {
		return false
	}
	i.SetFolded(!i.folded)
	return true
}

func (i *NodeItem) Render(width int) string {
	return i.render(width, func(w int) string { return strings.Join(i.Rows(i.node, w), "\n") })
}

func (i *NodeItem) clock() time.Time {
	if i.now.IsZero() {
		return time.Now()
	}
	return i.now
}

func (i *NodeItem) Rows(node view.Node, w int) []string {
	c := i.common
	st := c.Styles
	w = max(w, 1)
	switch node.Kind {
	case Stack:
		var rows []string
		for _, child := range node.Children {
			rows = append(rows, i.Rows(child, w)...)
		}
		return rows
	case view.Emblem:
		return i.emblemRows(node, w)
	case view.Markdown:
		return strings.Split(i.md.Render(node.Text, w), "\n")
	case view.Code:
		return i.codeRows(node, w)
	case view.Diff:
		return i.diffRows(node, w)
	case view.Rule:
		label := "── " + node.Label
		if node.Detail != "" {
			label += " · " + node.Detail
		}
		label = stylepkg.Fit(label+" ", w)
		return []string{st.Base.Accent.Render(label + strings.Repeat("─", max(w-ansi.StringWidth(label), 0)))}
	case view.Row:
		return []string{rowLine(c, node, w)}
	case view.Table:
		return i.tableRows(node, w)
	case view.Chart:
		return i.chartRows(node, w)
	case view.Spark:
		return i.sparkRows(node, w)
	case view.Meter:
		return i.meterRows(node, w)
	case view.Image:
		return i.imageRows(node, w)
	case view.Block:
		if node.Label != "" && node.Class == "thinking" {
			return dialogpkg.SplitRows(hang(st.Base.Dim.Render(node.Marker), st.Chat.ThinkingText.Render(ansi.Wrap(strings.TrimRight(node.Text, "\n"), max(w-markerCols, 1), ""))))
		}
		return i.blockRows(node, w)
	case view.Notice:
		return dialogpkg.SplitRows(NewNoticeItem(c, i.md, string(node.Tone), node.Text, "").body(w))
	}
	if node.Marker != "" {
		return i.markedRows(node, w)
	}
	return textRows(c, node, w)
}

// markedRows is text behind its marker, wrapped under itself.
func (i *NodeItem) markedRows(node view.Node, w int) []string {
	text := i.common.toneStyle(node.Tone)
	if node.State == view.Done {
		text = text.Strikethrough(true)
	}
	body := max(w-markerCols, 1)
	lines := strings.Split(ansi.Wrap(node.Text, body, ""), "\n")
	for n, line := range lines {
		lines[n] = text.Render(line)
	}
	return dialogpkg.SplitRows(hang(i.mark(node), strings.Join(lines, "\n")))
}

func textRows(c *Common, node view.Node, w int) []string {
	text := c.toneStyle(node.Tone).Render(node.Text)
	if len(node.Spans) > 0 {
		text = spansText(c, node.Spans)
	}
	if strings.TrimSpace(ansi.Strip(text)) == "" {
		text = node.Label
	}
	return stylepkg.WrapRows(ansi.Wrap(text, w, ""), w)
}

func spansText(c *Common, spans []view.Span) string {
	parts := make([]string, len(spans))
	for n, span := range spans {
		style := c.toneStyle(span.Tone)
		lines := strings.Split(span.Text, "\n")
		for i, line := range lines {
			if line != "" {
				lines[i] = style.Render(line)
			}
		}
		parts[n] = strings.Join(lines, "\n")
	}
	return strings.Join(parts, "")
}

func rowLine(c *Common, node view.Node, w int) string {
	var left, right []string
	for _, child := range node.Children {
		text := c.toneStyle(child.Tone).Render(child.Text)
		if len(child.Spans) > 0 {
			text = spansText(c, child.Spans)
		}
		if child.End {
			right = append(right, text)
		} else {
			left = append(left, text)
		}
	}
	end := strings.Join(right, c.Styles.Base.Dim.Render(" │ "))
	for len(right) > 0 && ansi.StringWidth(end) > w*2/3 {
		right = right[:len(right)-1]
		end = strings.Join(right, c.Styles.Base.Dim.Render(" │ "))
	}
	begin := ""
	for n, text := range left {
		next := text
		if n > 0 {
			next = begin + " " + text
		}
		if n > 0 && ansi.StringWidth(next)+stylepkg.ColumnGap+ansi.StringWidth(end) > w {
			break
		}
		begin = next
	}
	return stylepkg.Columns(begin, end, w)
}

func (i *NodeItem) codeRows(node view.Node, w int) []string {
	style := i.common.toneStyle(node.Tone)
	var rows []string
	for _, line := range strings.Split(strings.ReplaceAll(node.Text, "\t", strings.Repeat(" ", stylepkg.DiffTabWidth)), "\n") {
		if i.folded {
			rows = append(rows, style.Render(stylepkg.Fit(line, w)))
			continue
		}
		for _, part := range strings.Split(ansi.Wrap(line, w, ""), "\n") {
			rows = append(rows, style.Render(part))
		}
	}
	return rows
}

func (i *NodeItem) diffRows(node view.Node, w int) []string {
	st := i.common.Styles
	rows := []string{st.Base.Text.Render(stylepkg.Fit(node.Label, w))}
	numbers := 1
	texts := make([]string, len(node.Lines))
	for n, line := range node.Lines {
		numbers = max(numbers, len(strconv.Itoa(max(line.Old, line.New))))
		texts[n] = strings.ReplaceAll(line.Text, "\t", strings.Repeat(" ", stylepkg.DiffTabWidth))
	}
	highlighted := stylepkg.HighlightLines(node.Lang, texts)
	room := max(w-numbers-3, 1)
	for n, line := range node.Lines {
		if line.Op == "~" {
			rows = append(rows, st.Diff.LineNo.Render(fmt.Sprintf("%*s", numbers, "⋮")))
			continue
		}
		number, sign, signStyle, fill := line.New, " ", st.Diff.Context, lipgloss.Style{}
		switch line.Op {
		case "+":
			sign, signStyle, fill = "+", st.Diff.Added, st.Diff.AddedBg
		case "-":
			number, sign, signStyle, fill = line.Old, "-", st.Diff.Removed, st.Diff.RemovedBg
		}
		content := []string{highlighted[n]}
		if !i.folded {
			content = strings.Split(ansi.Wrap(highlighted[n], room, ""), "\n")
		}
		for k, part := range content {
			lead := st.Diff.LineNo.Render(fmt.Sprintf("%*d", numbers, number)) + " " + signStyle.Render(sign) + " "
			if k > 0 {
				lead = strings.Repeat(" ", numbers+3)
			}
			if line.Op == " " {
				rows = append(rows, stylepkg.Fit(lead+part, w))
			} else {
				rows = append(rows, stylepkg.FillLine(lead+part, fill, w))
			}
		}
	}
	return rows
}

func (i *NodeItem) mark(node view.Node) string {
	st := i.common.Styles.Base
	switch node.State {
	case view.Running, view.Quiet:
		return st.Accent.Render(i.common.spinner(i.clock()))
	case view.Waiting:
		return st.Warning.Render(stylepkg.WaitingFrame)
	case view.Done:
		return st.Success.Render(cmp.Or(node.Marker, "●"))
	case view.Failed:
		return st.Error.Render(cmp.Or(node.Marker, "●"))
	}
	return st.Dim.Render(node.Marker)
}

func seconds(ms int64) string {
	if ms >= 60_000 {
		return fmt.Sprintf("%dm%02ds", ms/60_000, ms/1000%60)
	}
	if ms < 10_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%ds", ms/1000)
}

func (i *NodeItem) blockRows(node view.Node, w int) []string {
	st := i.common.Styles
	if node.State == view.Still && node.Marker == "" {
		rows := []string{stylepkg.Fit(st.Base.Accent.Bold(true).Render(node.Label)+"  "+st.Base.Dim.Render(node.Detail), w)}
		for _, child := range node.Children {
			rows = append(rows, i.Rows(child, w)...)
		}
		return rows
	}
	head := strings.TrimSpace(i.mark(node)+" ") + " " + st.Tool.Title.Render(node.Label)
	if node.Detail != "" {
		head += st.Tool.Args.Render("(" + strings.ReplaceAll(node.Detail, "\n", " ") + ")")
	}
	switch {
	case node.Took > 0:
		head += st.Base.Dim.Render(" · " + seconds(node.Took))
	case node.Since > 0 && node.State == view.Running && node.Tail:
		head += st.Base.Dim.Render(" · " + strconv.FormatInt(max(i.clock().UnixMilli()-node.Since, 0)/1000, 10) + "s")
	}
	out := []string{stylepkg.Fit(head, w)}
	clipped := ansi.StringWidth(head) > w
	body := max(w-ansi.StringWidth(toolConnector), 1)
	pad := strings.Repeat(" ", ansi.StringWidth(toolConnector))
	if !i.folded && clipped {
		for _, line := range strings.Split(ansi.Wrap(node.Detail, body, ""), "\n") {
			out = append(out, pad+st.Tool.Args.Render(line))
		}
	}
	var rows []string
	for _, child := range node.Children {
		rows = append(rows, i.childRows(child, body)...)
	}
	shown, hidden := rows, 0
	limit := unfoldedRows
	if i.folded {
		limit = node.Peek
	}
	if (i.folded || node.Tail) && len(rows) > limit {
		hidden = len(rows) - limit
		if node.Tail {
			shown = rows[hidden:]
		} else {
			shown = rows[:limit]
		}
	}
	more := func() string {
		words := "more lines"
		if node.Tail {
			words = "earlier lines"
		}
		return st.Base.Dim.Render(stylepkg.Fit(stylepkg.FirstFit(body, fmt.Sprintf("… %d %s (click or ctrl+o)", hidden, words), fmt.Sprintf("… %d %s", hidden, words)), body))
	}
	var under []string
	if hidden > 0 && node.Tail && limit > 0 {
		under = append(under, more())
	}
	under = append(under, shown...)
	if node.Text != "" {
		tone := view.Muted
		if node.State == view.Failed {
			tone = view.Error
		}
		under = append(under, i.common.toneStyle(tone).Render(stylepkg.Fit(base.FirstLine(node.Text), body)))
	}
	if hidden > 0 && (!node.Tail || limit == 0) {
		under = append(under, more())
	} else if i.folded && clipped && hidden == 0 {
		under = append(under, st.Base.Dim.Render(stylepkg.FirstFit(body, "… (click or ctrl+o)", "…")))
	}
	for n, row := range under {
		if n == 0 {
			row = st.Base.Dim.Render(toolConnector) + row
		} else {
			row = pad + row
		}
		out = append(out, row)
	}
	return out
}

func (i *NodeItem) childRows(child view.Node, w int) []string {
	if child.ID == "" || child.State == view.Running {
		return i.Rows(child, w)
	}
	if kept, ok := i.kept[child.ID]; ok && kept.width == w && len(kept.from.Text) == len(child.Text) && kept.from.State == child.State && len(kept.from.Children) == len(child.Children) {
		return kept.rows
	}
	rows := i.Rows(child, w)
	if i.kept == nil {
		i.kept = map[string]keptRows{}
	}
	i.kept[child.ID] = keptRows{width: w, from: child, rows: rows}
	return rows
}

func (i *NodeItem) tableRows(node view.Node, w int) []string {
	st := i.common.Styles
	var rows []string
	if node.Label != "" {
		rows = append(rows, st.Base.Accent.Bold(true).Render(node.Label))
	}
	cells := node.Rows
	if len(node.Columns) > 0 {
		head := make([]view.Cell, len(node.Columns))
		for n, column := range node.Columns {
			head[n] = view.Cell{Text: column.Label, Tone: view.Dim}
		}
		cells = append([][]view.Cell{head}, cells...)
	}
	var widths []int
	for _, row := range cells {
		for n, cell := range row {
			if n >= len(widths) {
				widths = append(widths, 0)
			}
			widths[n] = max(widths[n], ansi.StringWidth(cell.Text))
		}
	}
	for _, row := range cells {
		line := ""
		for n, cell := range row {
			if widths[n] == 0 {
				continue
			}
			fill := strings.Repeat(" ", widths[n]-ansi.StringWidth(cell.Text))
			text := i.common.toneStyle(cell.Tone).Render(cell.Text)
			if n < len(node.Columns) && node.Columns[n].Right {
				line += fill + text
			} else {
				line += text + fill
			}
			line += "  "
		}
		rows = append(rows, stylepkg.Fit(strings.TrimRight(line, " "), w))
	}
	return rows
}

func (i *NodeItem) chartRows(node view.Node, w int) []string {
	label, value, most := 0, 0, 0.0
	for _, point := range node.Points {
		label = max(label, ansi.StringWidth(point.Label))
		value = max(value, ansi.StringWidth(point.Text))
		most = max(most, point.Value)
	}
	label = min(label, w/3)
	room := max(w-label-value-3, 1)
	rows := make([]string, 0, len(node.Points))
	for _, point := range node.Points {
		barWidth := 0
		if most > 0 {
			barWidth = int(point.Value / most * float64(room))
		}
		if barWidth == 0 && point.Value > 0 {
			barWidth = 1
		}
		name := stylepkg.Fit(point.Label, label)
		name += strings.Repeat(" ", max(label-ansi.StringWidth(name), 0))
		rows = append(rows, stylepkg.Fit(i.common.toneStyle(view.Muted).Render(name)+" "+i.common.toneStyle(view.Accent).Render(strings.Repeat("█", barWidth))+" "+i.common.toneStyle(view.Plain).Render(point.Text), w))
	}
	return rows
}

const meterLabel = 18

const meterBar = 40

func (i *NodeItem) meterRows(node view.Node, w int) []string {
	c := i.common
	label := min(meterLabel, w/3)
	value := ansi.StringWidth(node.Text)
	room := min(max(w-label-value-2, 1), meterBar)
	filled := int(math.Round(min(max(node.Fill, 0), 1) * float64(room)))
	if filled == 0 && node.Fill > 0 {
		filled = 1
	}
	tone := node.Tone
	if tone == view.Plain {
		tone = view.Accent
	}
	name := stylepkg.Fit(node.Label, label)
	name += strings.Repeat(" ", max(label-ansi.StringWidth(name), 0))
	meter := c.toneStyle(tone).Render(strings.Repeat("█", filled)) + c.toneStyle(view.Dim).Render(strings.Repeat("░", room-filled))
	rows := []string{stylepkg.Fit(c.toneStyle(view.Muted).Render(name)+meter+" "+c.toneStyle(view.Plain).Render(node.Text), w)}
	if node.Detail != "" {
		indent := strings.Repeat(" ", label)
		for _, line := range stylepkg.WrapRows(ansi.Wrap(node.Detail, max(w-label, 1), ""), max(w-label, 1)) {
			rows = append(rows, indent+c.toneStyle(view.Dim).Render(line))
		}
	}
	return rows
}

var sparkLevels = []rune("▁▂▃▄▅▆▇█")

func (i *NodeItem) sparkRows(node view.Node, w int) []string {
	points := node.Points[max(len(node.Points)-w, 0):]
	if len(points) == 0 {
		return nil
	}
	low := slices.MinFunc(points, func(a, b view.Point) int { return compare(a.Value, b.Value) })
	high := slices.MaxFunc(points, func(a, b view.Point) int { return compare(a.Value, b.Value) })
	line := make([]rune, len(points))
	for n, point := range points {
		level := len(sparkLevels) - 1
		if high.Value > low.Value {
			level = int((point.Value - low.Value) / (high.Value - low.Value) * float64(len(sparkLevels)-1))
		}
		line[n] = sparkLevels[level]
	}
	return []string{
		i.common.toneStyle(view.Accent).Render(string(line)),
		stylepkg.Fit(i.common.toneStyle(view.Muted).Render(fmt.Sprintf("%d · min %s · max %s · last %s", len(node.Points), low.Text, high.Text, points[len(points)-1].Text)), w),
	}
}

func compare(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (i *NodeItem) imageRows(node view.Node, w int) []string {
	name := stylepkg.Fit(i.common.Styles.Base.Dim.Render("["+node.Label+"]"), w)
	if i.common.Images == nil {
		return []string{name}
	}
	return append(i.common.Images.Rows(node.ID, node.Lang, node.Data), name)
}
