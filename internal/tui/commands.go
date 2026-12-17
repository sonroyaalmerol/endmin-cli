package tui

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/sonroyaalmerol/endmin-cli/core"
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
	{name: "/scoped-models", desc: "configure primary and scoped task model pools"},
	{name: "/new", desc: "start a new session"},
	{name: "/resume", desc: "resume a previous session"},
	{name: "/session", desc: "show session info"},
	{name: "/setup", desc: "set up models, GitHub, other devices and more"},
	{name: "/settings", desc: "edit settings"},
	{name: "/providers", desc: "show provider status"},
	{name: "/usage", desc: "refresh plan quota in the footer"},
	{name: "/login", desc: "store a provider API key"},
	{name: "/logout", desc: "remove a stored API key"},
	{name: "/update-agy", desc: "install or update the agy CLI"},
	{name: "/name", desc: "name the session"},
	{name: "/export", desc: "export the transcript"},
	{name: "/copy", desc: "copy the last reply"},
	{name: "/reload", desc: "reload settings and models"},
	{name: "/hotkeys", desc: "show keyboard shortcuts"},
	{name: "/metrics", desc: "open token and cost metrics dashboard"},
	{name: "/mouse", desc: "toggle mouse clicks"},
	{name: "/quit", desc: "quit endmin"},
	{name: "/exit", desc: "quit endmin"},
}

var hotkeyCommandRows = [][2]string{
	{switchWorkflowSlash, switchWorkflowDesc},
	{secretsSlash, secretsDesc},
	{instructionsSlash, instructionsDesc},
	{memorySlash, memoryDesc},
	{undoSlash + ", " + redoSlash, "undo file changes, or bring them back"},
	{changesSlash, changesDesc},
	{awaySlash, awayDesc},
	{gitInitSlash, gitInitDesc},
	{"/<skill>", "run a skill"},
	{"/model", "choose the model"},
	{"/thinking, /effort", "choose the effort"},
	{"/scoped-models", "configure primary and scoped task model pools"},
	{"/settings", "edit settings"},
	{"/providers", "provider status"},
	{"/usage", "refresh plan quota in the footer"},
	{"/login, /logout", "manage API keys"},
	{"/update-agy", "install or update the agy CLI"},
	{"/reload", "reload settings and models"},
	{"/name, /export, /copy", "session tools"},
	{"/session, /resume, /new", "session management"},
	{"/hotkeys", "show this table"},
	{"/metrics", "open token and cost metrics dashboard"},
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
		km.Editor.PasteImage,
		km.Global.ExternalEditor,
		km.Global.Metrics,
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

func renderInfoBlock(st Styles, title string, rows []blockRow) (string, string) {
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
			line += strings.Repeat(" ", ColumnGap) + st.Base.Dim.Render(row.value)
			plainLine += strings.Repeat(" ", ColumnGap) + row.value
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
	for _, name := range core.Commands() {
		item := compItem{name: "/" + name}
		switch item.name {
		case switchWorkflowSlash:
			item.desc = switchWorkflowDesc
		case secretsSlash:
			item.desc = secretsDesc
		case instructionsSlash:
			item.desc = instructionsDesc
		case memorySlash:
			item.desc = memoryDesc
		case undoSlash:
			item.desc = undoDesc
		case redoSlash:
			item.desc = redoDesc
		case gitInitSlash:
			item.desc = gitInitDesc
		case awaySlash:
			item.desc = awayDesc
		case changesSlash:
			item.desc = changesDesc
		}
		commands = append(commands, item)
	}
	return commands
}

// skillDescRunes bounds how much of a skill's description the list shows.
const skillDescRunes = 80

// withSkills adds the skills the user can run to commands.
func withSkills(commands []compItem, skills []core.SkillCommand) []compItem {
	for _, s := range skills {
		desc := "skill: " + s.Description
		if runes := []rune(desc); len(runes) > skillDescRunes {
			desc = string(runes[:skillDescRunes-1]) + "…"
		}
		commands = append(commands, compItem{name: "/" + s.Name, desc: desc})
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
	for _, name := range core.Commands() {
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

const nameUsage = "usage: /name <title>"

func (a *ui) nameCommand(arg string) tea.Cmd {
	title := strings.TrimSpace(arg)
	if title == "" {
		a.notice("warning", nameUsage)
		return a.commitCmd()
	}
	if renamer, ok := a.run.(Renamer); ok {
		renamer.Rename(title)
		a.sessionName = title
		a.notice("info", "named the session: "+title)
		return a.commitCmd()
	}
	if a.journal == nil {
		a.pendingName = title
		a.sessionName = title
		a.notice("info", "named the session: "+title)
		return a.commitCmd()
	}
	a.journalFailed(a.journal.SetName(title))
	a.sessionName = title
	a.notice("info", "named the session: "+title)
	return a.commitCmd()
}

func (a *ui) exportCommand(arg string) tea.Cmd {
	path := strings.TrimSpace(arg)
	defaultPath := path == ""
	if defaultPath {
		path = filepath.Join(cmp.Or(a.opts.LocalDir, a.opts.Cwd), "endmin-session-"+a.exportID()+".md")
	}
	text := strings.Join(a.committed, "\n\n")
	if defaultPath {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			a.notice("error", "export: "+err.Error())
			return a.commitCmd()
		}
		_, writeErr := file.WriteString(text)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			a.notice("error", "export: "+err.Error())
			return a.commitCmd()
		}
	} else if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		a.notice("error", "export: "+err.Error())
		return a.commitCmd()
	}
	a.notice("info", "exported to "+path)
	return a.commitCmd()
}

func (a *ui) exportID() string {
	if a.journal != nil && a.journal.ID() != "" {
		return a.journal.ID()
	}
	return time.Now().Format("20060102-150405")
}

func (a *ui) copyCommand() tea.Cmd {
	text := a.lastAssistant
	if strings.TrimSpace(text) == "" {
		text = lastAssistantText(a.tr.Items())
	}
	if strings.TrimSpace(text) == "" {
		a.notice("warning", "no assistant message to copy")
		return a.commitCmd()
	}
	a.notice("info", "copied the last assistant message")
	return tea.Batch(a.copyText(text), a.commitCmd())
}

func lastAssistantText(items []ListItem) string {
	text := ""
	for _, item := range items {
		if itemKind(item) != kindAssistant {
			continue
		}
		if value := itemText(item); strings.TrimSpace(value) != "" {
			text = value
		}
	}
	return text
}

const maxCompletions = 5

type completionKind int

const (
	completionNone completionKind = iota
	completionSlash
	completionFile
)

type compItem struct {
	name string
	desc string
}

type completer struct {
	commands   []compItem
	files      []string
	kind       completionKind
	items      []compItem
	cursor     int
	start      int
	end        int
	suppressed bool
	lastValue  string
}

func newCompleter(commands []compItem) *completer {
	return &completer{commands: commands}
}

func (c *completer) setFiles(files []string) {
	c.files = files
}

func (c *completer) active() bool {
	return c.kind != completionNone && len(c.items) > 0
}

func (c *completer) close() {
	c.kind = completionNone
	c.items = nil
	c.cursor = 0
	c.start = 0
	c.end = 0
}

func (c *completer) suppress(value string) {
	c.close()
	c.suppressed = true
	c.lastValue = value
}

func (c *completer) selected() (compItem, bool) {
	if c.cursor < 0 || c.cursor >= len(c.items) {
		return compItem{}, false
	}
	return c.items[c.cursor], true
}

func (c *completer) update(value string, cursor int) bool {
	c.close()
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(value) {
		cursor = len(value)
	}
	start := cursor
	for start > 0 && !isTokenSpace(value[start-1]) {
		start--
	}
	if start == 0 && start < cursor && value[start] == '/' && !strings.ContainsAny(value[start:cursor], " \n\t") {
		query := value[start+1 : cursor]
		items := append([]compItem(nil), c.commands...)
		if query != "" {
			items = rankCommandItems(query, c.commands)
		}
		if len(items) == 0 {
			return false
		}
		c.kind = completionSlash
		c.items = items
		c.start = start
		c.end = cursor
		return true
	}
	if start >= len(value) || value[start] != '@' || cursor <= start {
		return false
	}
	query := value[start+1 : cursor]
	if strings.ContainsAny(query, "\n\t") {
		return false
	}
	items := RankMatches(query, c.files, maxCompletions)
	if len(items) == 0 {
		return false
	}
	c.kind = completionFile
	c.items = make([]compItem, 0, len(items))
	for _, name := range items {
		c.items = append(c.items, compItem{name: name})
	}
	c.start = start
	c.end = cursor
	return true
}

func rankCommandItems(query string, commands []compItem) []compItem {
	names := make([]string, 0, len(commands))
	for _, command := range commands {
		names = append(names, command.name)
	}
	matched := RankMatches(query, names, 0)
	exact := "/" + query
	ordered := make([]string, 0, len(matched))
	for _, name := range matched {
		if name == exact {
			ordered = append(ordered, name)
		}
	}
	for _, name := range matched {
		if name != exact {
			ordered = append(ordered, name)
		}
	}
	out := make([]compItem, 0, len(ordered))
	for _, name := range ordered {
		for _, command := range commands {
			if command.name == name {
				out = append(out, command)
				break
			}
		}
	}
	return out
}

func (c *completer) move(delta int) {
	count := len(c.items)
	if count == 0 {
		c.cursor = 0
		return
	}
	c.cursor = (c.cursor + delta) % count
	if c.cursor < 0 {
		c.cursor += count
	}
}

func (c *completer) accept(value string) (string, int, bool) {
	if !c.active() || c.cursor < 0 || c.cursor >= len(c.items) {
		return value, 0, false
	}
	if c.start < 0 || c.end > len(value) || c.start > c.end {
		return value, 0, false
	}
	choice := c.items[c.cursor].name
	updated := value[:c.start] + choice + value[c.end:]
	position := c.start + len(choice)
	c.close()
	return updated, position, true
}

func (c *completer) view(lay Layout, st Styles, maxRows int) string {
	if !c.active() {
		return ""
	}
	content := lay.Content()
	rows := min(maxCompletions, CompleterMaxRows, max(maxRows, 1))
	start := 0
	if c.cursor >= rows {
		start = c.cursor - rows + 1
	}
	if start > len(c.items)-rows {
		start = max(len(c.items)-rows, 0)
	}
	end := min(start+rows, len(c.items))
	nameWidth := 0
	for i := start; i < end; i++ {
		nameWidth = max(nameWidth, lipgloss.Width(c.items[i].name))
	}
	if nameWidth > content/2 {
		nameWidth = content / 2
	}
	gap := strings.Repeat(" ", ColumnGap)
	lines := make([]string, 0, end-start+1)
	for i := start; i < end; i++ {
		item := c.items[i]
		name := item.name
		if pad := nameWidth - lipgloss.Width(name); pad > 0 {
			name += strings.Repeat(" ", pad)
		}
		desc := item.desc
		if desc != "" && lay.Compact && content-nameWidth-ColumnGap-2 < 12 {
			desc = ""
		}
		row := "  " + st.Dialog.Text.Render(name)
		if i == c.cursor {
			row = "→ " + name
		}
		if desc != "" {
			if i == c.cursor {
				row += gap + desc
			} else {
				row += gap + st.Dialog.Dim.Render(desc)
			}
		}
		if i == c.cursor {
			row = st.Dialog.Selected.Width(content).Render(Fit(row, content))
		} else {
			row = Fit(row, content)
		}
		lines = append(lines, Indent(row, Gutter))
	}
	if len(c.items) > rows {
		count := st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", c.cursor+1, len(c.items)))
		lines = append(lines, Indent(Fit(count, content), Gutter))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func (c *completer) handle(msg tea.KeyPressMsg) (accepted bool, closed bool) {
	if !c.active() {
		return false, false
	}
	km := DefaultKeyMap().Completer
	switch {
	case key.Matches(msg, km.Prev):
		c.move(-1)
		return false, false
	case key.Matches(msg, km.Next):
		c.move(1)
		return false, false
	case key.Matches(msg, km.Accept):
		return true, false
	case key.Matches(msg, km.Dismiss):
		c.close()
		return false, true
	}
	return false, false
}

func isTokenSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r':
		return true
	}
	return false
}
