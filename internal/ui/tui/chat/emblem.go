package chat

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// visor is the mark, and beside each row what each cell of it is: f a fin,
// s the shell, v the visor, g its glint.
var visor = [...][2]string{
	{"▗▖           ▗▖", "ff           ff"},
	{"▐█▙▄▄▄▄▄▄▄▄▄▟█▌", "fsssssssssssssf"},
	{"▐█▀▀▀▀▀▀▀▀▀▀▀█▌", "sssssssssssssss"},
	{"▐▌ ━━━━━━━━━ ▐▌", "ss gvvvvvvvv ss"},
	{" ▜▙▄▄▄▄▄▄▄▄▄▟▛ ", " sssssssssssss "},
}

const (
	visorCols = 15
	// emblemMinWidth is the narrowest the mark sits beside the text.
	emblemMinWidth = 48
	emblemGap      = 3
)

// paintedVisor is the mark in its colors, drawn once.
var paintedVisor = func() []string {
	fg := func(hex string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)) }
	paint := map[byte]lipgloss.Style{
		'f': fg(stylepkg.HexAccent),
		's': fg(stylepkg.HexShell),
		'v': fg(stylepkg.HexAccent),
		'g': fg(stylepkg.HexGlint),
	}
	rows := make([]string, len(visor))
	for n, row := range visor {
		out := ""
		roles := row[1]
		for i, r := range []rune(row[0]) {
			role := byte(' ')
			if i < len(roles) {
				role = roles[i]
			}
			if style, ok := paint[role]; ok && r != ' ' {
				out += style.Render(string(r))
			} else {
				out += string(r)
			}
		}
		rows[n] = out
	}
	return rows
}()

// emblemRows is the mark with the children beside it in a frame, or the
// children alone where the mark does not fit.
func (i *NodeItem) emblemRows(node view.Node, w int) []string {
	st := i.common.Styles
	if w < emblemMinWidth {
		var rows []string
		for _, child := range node.Children {
			rows = append(rows, i.Rows(child, w)...)
		}
		return rows
	}
	inner := w - 4
	textW := inner - visorCols - emblemGap
	var text []string
	for n, child := range node.Children {
		if n == 1 {
			text = append(text, "")
		}
		text = append(text, i.Rows(child, textW)...)
	}
	height := max(len(text), len(paintedVisor))
	top := (height - len(paintedVisor)) / 2
	border := st.Border.Accent
	rows := make([]string, 0, height+2)
	rows = append(rows, border.Render("╭"+strings.Repeat("─", w-2)+"╮"))
	for n := range height {
		mark := strings.Repeat(" ", visorCols)
		if k := n - top; k >= 0 && k < len(paintedVisor) {
			mark = paintedVisor[k]
		}
		line := ""
		if n < len(text) {
			line = text[n]
		}
		body := mark + strings.Repeat(" ", emblemGap) + line
		body += strings.Repeat(" ", max(inner-ansi.StringWidth(body), 0))
		rows = append(rows, border.Render("│ ")+body+border.Render(" │"))
	}
	return append(rows, border.Render("╰"+strings.Repeat("─", w-2)+"╯"))
}
