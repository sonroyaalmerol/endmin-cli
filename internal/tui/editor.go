package tui

import (
	"os"
	"os/exec"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	maxHistory        = 200
	editorPlaceholder = "Type a message…"
)

type externalEditMsg struct {
	text string
	err  error
}

type editor struct {
	ta      textarea.Model
	history []string
	hindex  int
	draft   string
	kill    string
	width   int
	mask    bool
	// drawn is the input as the last layout drew it, with its gutter. Every
	// update ends in a layout, so it is never older than what it shows.
	drawn string
}

func newEditor(width int, st Styles) editor {
	model := textarea.New()
	model.Placeholder = editorPlaceholder
	model.ShowLineNumbers = false
	model.Prompt = ""
	model.DynamicHeight = true
	model.MinHeight = 1
	model.MaxHeight = EditorMaxRows
	model.SetStyles(textareaStyles(st))
	e := editor{ta: model, hindex: -1, width: width}
	e.setSize(width, EditorMaxRows)
	return e
}

func textareaStyles(st Styles) textarea.Styles {
	out := textarea.DefaultDarkStyles()
	base := lipgloss.NewStyle()
	out.Focused.Base = base
	out.Blurred.Base = base
	out.Focused.Text = st.Editor.Text
	out.Blurred.Text = st.Editor.Muted
	out.Focused.CursorLine = lipgloss.NewStyle()
	out.Blurred.CursorLine = lipgloss.NewStyle()
	out.Focused.Placeholder = st.Editor.Placeholder
	out.Blurred.Placeholder = st.Editor.Placeholder
	out.Focused.Prompt = st.Editor.Accent
	out.Blurred.Prompt = st.Editor.Dim
	out.Cursor = textarea.CursorStyle{
		Color: lipgloss.Color(HexText),
		Shape: tea.CursorBar,
		Blink: true,
	}
	return out
}

func (e *editor) setSize(width, maxRows int) {
	if width < 4 {
		width = 4
	}
	e.width = width
	// The limit first: setting the width works the height out from it.
	e.ta.MaxHeight = min(max(maxRows, 1), EditorMaxRows)
	e.ta.SetWidth(width - Gutter - EditorPromptWidth)
}

// layout sizes the input and draws it. The textarea learns which rows there
// are to scroll to only by drawing them, so text that was just pasted takes a
// second look: without it the first frame would show the wrong end of it.
func (e *editor) layout(width, maxRows int) {
	e.setSize(width, maxRows)
	text := e.draw()
	offset := e.ta.ScrollYOffset()
	e.setSize(width, maxRows)
	if e.ta.ScrollYOffset() != offset {
		text = e.draw()
	}
	e.drawn = e.indent(text)
}

func (e *editor) draw() string {
	if e.mask {
		return e.maskedText()
	}
	return e.ta.View()
}

func (e *editor) setPlaceholder(text string) {
	e.ta.Placeholder = text
}

func (e *editor) focus() tea.Cmd {
	return e.ta.Focus()
}

func (e *editor) value() string {
	return e.ta.Value()
}

func (e *editor) setValue(value string) {
	e.drawn = ""
	e.ta.SetValue(value)
	e.ta.MoveToEnd()
}

func (e *editor) setValueAt(value string, offset int) {
	e.drawn = ""
	e.ta.SetValue(value)
	e.ta.MoveToBegin()
	if offset < 0 {
		offset = 0
	}
	if offset > len(value) {
		offset = len(value)
	}
	prefix := value[:offset]
	lines := strings.Split(prefix, "\n")
	for i := 1; i < len(lines); i++ {
		e.ta.CursorDown()
	}
	e.ta.SetCursorColumn(len(lines[len(lines)-1]))
	e.hindex = -1
}

// insert puts text in at the cursor.
func (e *editor) insert(text string) {
	e.drawn = ""
	e.ta.InsertString(text)
	e.hindex = -1
}

func (e *editor) reset() {
	e.drawn = ""
	e.ta.Reset()
	e.hindex = -1
	e.draft = ""
}

func (e *editor) empty() bool {
	return strings.TrimSpace(e.ta.Value()) == ""
}

func (e *editor) update(msg tea.KeyPressMsg) tea.Cmd {
	e.drawn = ""
	km := DefaultKeyMap().Editor
	if key.Matches(msg, km.Newline) {
		e.ta.InsertString("\n")
		e.hindex = -1
		return nil
	}
	if key.Matches(msg, km.Yank) {
		if e.kill != "" {
			e.ta.InsertString(e.kill)
		}
		return nil
	}
	before := e.ta.Value()
	var cmd tea.Cmd
	e.ta, cmd = e.ta.Update(msg)
	after := e.ta.Value()
	if key.Matches(msg, km.KillLine, km.KillToStart, km.DeleteWord, km.DeleteWordAlt) {
		if removed, ok := removedText(before, after); ok && !e.mask {
			e.kill = removed
		}
	}
	if !key.Matches(msg, km.CursorUp, km.CursorDown, km.CursorPrev, km.CursorNext) {
		e.hindex = -1
	}
	return cmd
}

func (e *editor) atFirstLine() bool {
	return e.ta.Line() <= 0
}

func (e *editor) atLastLine() bool {
	return e.ta.Line() >= e.ta.LineCount()-1
}

func (e *editor) cursorOffset() int {
	value := e.ta.Value()
	lines := strings.Split(value, "\n")
	line := e.ta.Line()
	if line < 0 {
		line = 0
	}
	if line >= len(lines) {
		line = len(lines) - 1
	}
	offset := 0
	for i := 0; i < line; i++ {
		offset += len(lines[i]) + 1
	}
	runes := []rune(lines[line])
	col := e.ta.Column()
	if col < 0 {
		col = 0
	}
	if col > len(runes) {
		col = len(runes)
	}
	return offset + len(string(runes[:col]))
}

func (e *editor) pushHistory(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if len(e.history) > 0 && e.history[len(e.history)-1] == text {
		e.hindex = -1
		return
	}
	e.history = append(e.history, text)
	if len(e.history) > maxHistory {
		e.history = append([]string(nil), e.history[len(e.history)-maxHistory:]...)
	}
	e.hindex = -1
}

func (e *editor) prevHistory() bool {
	if len(e.history) == 0 {
		return false
	}
	if e.hindex == -1 {
		e.draft = e.ta.Value()
		e.hindex = len(e.history) - 1
	} else if e.hindex > 0 {
		e.hindex--
	} else {
		return true
	}
	e.setValue(e.history[e.hindex])
	return true
}

func (e *editor) nextHistory() bool {
	if e.hindex == -1 {
		return false
	}
	if e.hindex < len(e.history)-1 {
		e.hindex++
		e.setValue(e.history[e.hindex])
		return true
	}
	e.hindex = -1
	e.setValue(e.draft)
	return true
}

func (e *editor) view() string {
	if e.drawn == "" {
		return e.indent(e.draw())
	}
	return e.drawn
}

// indent puts the gutter in front of every line, in one pass.
func (e *editor) indent(text string) string {
	out := make([]byte, 0, len(text)+(strings.Count(text, "\n")+1)*Gutter)
	for rest := text; ; {
		line, more, found := strings.Cut(rest, "\n")
		for range Gutter {
			out = append(out, ' ')
		}
		out = append(out, line...)
		if !found {
			return base.Own(out)
		}
		out = append(out, '\n')
		rest = more
	}
}

func (e *editor) maskedText() string {
	value := e.ta.Value()
	line := e.ta.Line()
	column := e.ta.Column()
	e.ta.SetValue(strings.Repeat("•", len([]rune(value))))
	view := e.ta.View()
	e.ta.SetValue(value)
	e.ta.MoveToBegin()
	for i := 0; i < line; i++ {
		e.ta.CursorDown()
	}
	e.ta.SetCursorColumn(column)
	return view
}

func (e *editor) externalEditor() tea.Cmd {
	file, err := os.CreateTemp("", "endmin-*.md")
	if err != nil {
		return func() tea.Msg { return externalEditMsg{err: err} }
	}
	path := file.Name()
	_, writeErr := file.WriteString(e.ta.Value())
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		removeFile(path)
		problem := writeErr
		if problem == nil {
			problem = closeErr
		}
		return func() tea.Msg { return externalEditMsg{err: problem} }
	}
	argv := splitEditorCommand(editorCommand())
	if len(argv) == 0 {
		argv = []string{defaultEditorCommand}
	}
	cmd := exec.Command(argv[0], append(argv[1:], path)...)
	return tea.ExecProcess(cmd, func(runErr error) tea.Msg {
		defer removeFile(path)
		if runErr != nil {
			return externalEditMsg{err: runErr}
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return externalEditMsg{err: readErr}
		}
		return externalEditMsg{text: string(data)}
	})
}

func removeFile(path string) {
	if err := os.Remove(path); err != nil {
		return
	}
}

func editorCommand() string {
	if value := strings.TrimSpace(os.Getenv("VISUAL")); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv("EDITOR")); value != "" {
		return value
	}
	return defaultEditorCommand
}

// splitEditorCommand splits an editor command line into argv. It is
// quote-aware, so editor paths that contain spaces — the normal case on Windows,
// where editors live under `C:\Program Files` — stay a single argument.
// Both single and double quotes group a token, and a backslash escapes the next
// character only when it precedes a quote or another backslash; that keeps
// Windows paths such as `C:\Tools\ed.exe` intact.
func splitEditorCommand(command string) []string {
	argv := make([]string, 0, 4)
	token := make([]byte, 0, 32)
	var quote byte
	started := false
	flush := func() {
		if started {
			argv = append(argv, string(token))
			token = token[:0]
			started = false
		}
	}
	for index := 0; index < len(command); index++ {
		ch := command[index]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if ch == '\\' && quote == '"' && index+1 < len(command) {
				next := command[index+1]
				if next == '"' || next == '\\' {
					index++
					token = append(token, next)
					continue
				}
			}
			token = append(token, ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			started = true
		case '\\':
			if index+1 < len(command) {
				next := command[index+1]
				if next == '\'' || next == '"' || next == '\\' || next == ' ' {
					index++
					token = append(token, next)
					started = true
					continue
				}
			}
			token = append(token, ch)
			started = true
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			token = append(token, ch)
			started = true
		}
	}
	flush()
	return argv
}

func removedText(before, after string) (string, bool) {
	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	end := 0
	for end < len(before)-start && end < len(after)-start && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}
	if len(before)-start-end <= 0 {
		return "", false
	}
	return before[start : len(before)-end], true
}
