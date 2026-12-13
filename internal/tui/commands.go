package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/lipgloss/v2"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type commandDef struct {
	name     string
	desc     string
	needsArg bool
}

var localCommands = []commandDef{
	{name: "/model", desc: "choose the model"},
	{name: "/thinking", desc: "choose the thinking effort"},
	{name: "/effort", desc: "choose the thinking effort"},
	{name: "/scoped-models", desc: "pick the models to cycle"},
	{name: "/stage-models", desc: "edit per-stage model chains"},
	{name: "/new", desc: "start a new session"},
	{name: "/resume", desc: "resume a previous session"},
	{name: "/session", desc: "show session info"},
	{name: "/settings", desc: "edit settings"},
	{name: "/driver", desc: "choose the driver"},
	{name: "/providers", desc: "show provider status"},
	{name: "/login", desc: "store a provider API key"},
	{name: "/logout", desc: "remove a stored API key"},
	{name: "/name", desc: "name the session"},
	{name: "/export", desc: "export the transcript"},
	{name: "/copy", desc: "copy the last reply"},
	{name: "/reload", desc: "reload settings and models"},
	{name: "/hotkeys", desc: "show keyboard shortcuts"},
	{name: "/mouse", desc: "toggle mouse clicks"},
	{name: "/quit", desc: "quit endmin"},
	{name: "/exit", desc: "quit endmin"},
}

var hotkeyCommandRows = [][2]string{
	{"/model", "choose the model"},
	{"/thinking, /effort", "choose the effort"},
	{"/scoped-models", "pick the models to cycle"},
	{"/stage-models", "edit per-stage model chains"},
	{"/settings", "edit settings"},
	{"/driver", "choose the driver"},
	{"/providers", "provider status"},
	{"/login, /logout", "manage API keys"},
	{"/reload", "reload settings and models"},
	{"/name, /export, /copy", "session tools"},
	{"/session, /resume, /new", "session management"},
	{"/hotkeys", "show this table"},
	{"/mouse", "toggle mouse clicks"},
	{"/quit", "quit endmin"},
}

func hotkeyRows() [][2]string {
	km := DefaultKeyMap()
	bindings := []key.Binding{
		km.Editor.Submit,
		km.Editor.Newline,
		km.Global.Interrupt,
		km.Global.Quit,
		km.Global.QuitEmpty,
		km.Global.SelectModel,
		km.Global.NextModel,
		km.Global.CycleEffort,
		km.Global.SaveDefault,
		km.Global.ExpandTools,
		km.Global.ToggleThinking,
		km.Global.Suspend,
		km.Editor.HistoryPrev,
		km.Global.ExternalEditor,
	}
	rows := make([][2]string, 0, len(bindings)+len(hotkeyCommandRows))
	for _, binding := range bindings {
		help := binding.Help()
		rows = append(rows, [2]string{help.Key, help.Desc})
	}
	return append(rows, hotkeyCommandRows...)
}

type blockRow struct {
	mark   string
	label  string
	value  string
	good   bool
	accent bool
}

func renderInfoBlock(st styles.Styles, title string, rows []blockRow) (string, string) {
	width := 0
	for _, row := range rows {
		width = max(width, lipgloss.Width(row.label))
	}
	styled := make([]string, 0, len(rows)+1)
	plain := make([]string, 0, len(rows)+1)
	if title != "" {
		styled = append(styled, st.Base.Accent.Bold(true).Render(title))
		plain = append(plain, title)
	}
	for _, row := range rows {
		labelStyle := st.Base.Text
		if row.accent {
			labelStyle = st.Base.Accent
		}
		label := row.label + strings.Repeat(" ", max(width-lipgloss.Width(row.label), 0))
		line := labelStyle.Render(label)
		plainLine := label
		if row.mark != "" {
			mark := st.Base.Muted.Render(row.mark)
			if row.good {
				mark = st.Base.Success.Render(row.mark)
			}
			line = mark + " " + line
			plainLine = row.mark + " " + plainLine
		} else {
			line = "  " + line
			plainLine = "  " + plainLine
		}
		if row.value != "" {
			line += strings.Repeat(" ", styles.ColumnGap) + st.Base.Dim.Render(row.value)
			plainLine += strings.Repeat(" ", styles.ColumnGap) + row.value
		}
		styled = append(styled, line)
		plain = append(plain, strings.TrimRight(plainLine, " "))
	}
	return strings.Join(styled, "\n"), strings.Join(plain, "\n")
}

func hotkeyBlockRows() []blockRow {
	rows := make([]blockRow, 0, len(hotkeyRows()))
	for _, row := range hotkeyRows() {
		rows = append(rows, blockRow{label: row[0], value: row[1], accent: true})
	}
	return rows
}

func (a *ui) hotkeysCommand() tea.Cmd {
	styled, plain := renderInfoBlock(a.st, "Hotkeys", hotkeyBlockRows())
	a.tr.PushNote(plain, styled)
	return a.commitCmd()
}

func commandList() []compItem {
	commands := make([]compItem, 0, len(localCommands))
	for _, command := range localCommands {
		commands = append(commands, compItem{name: command.name, desc: command.desc})
	}
	for _, name := range workflow.Commands() {
		commands = append(commands, compItem{name: "/" + name})
	}
	return commands
}

func exactCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	name := fields[0]
	for _, command := range commandList() {
		if command.name == name {
			return name, true
		}
	}
	return "", false
}

func commandNeedsArg(name string) bool {
	for _, command := range localCommands {
		if command.name == name {
			return command.needsArg
		}
	}
	return false
}

func workflowCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	for _, name := range workflow.Commands() {
		if fields[0] == "/"+name {
			return fields[0], true
		}
	}
	return "", false
}

func localCommand(text string) (string, string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", "", false
	}
	name := fields[0]
	for _, command := range localCommands {
		if command.name == name {
			return name, strings.TrimSpace(strings.TrimPrefix(text, name)), true
		}
	}
	return "", "", false
}

func hotkeysText() string {
	_, plain := renderInfoBlock(styles.Styles{}, "Hotkeys", hotkeyBlockRows())
	return plain
}
