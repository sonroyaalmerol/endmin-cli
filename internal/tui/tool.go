package tui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

const toolPreviewLines = 5

var toolArgKeys = []string{"path", "file_path", "command", "cmd", "query", "pattern", "url", "prompt", "name", "job"}

type toolNameRule struct {
	prefix string
	apply  func(string) string
}

var toolNameRules = []toolNameRule{
	{prefix: "Run ", apply: stripRunPrefix},
	{prefix: "MCP Tool ", apply: func(title string) string { return strings.TrimPrefix(title, "MCP Tool ") }},
	{prefix: "mcp_", apply: stripMCPServer},
}

func stripRunPrefix(title string) string {
	rest := strings.TrimPrefix(title, "Run ")
	if rest == "" || strings.Contains(rest, " ") {
		return title
	}
	return rest
}

func stripMCPServer(title string) string {
	segments := strings.Split(title, "_")
	if len(segments) <= 2 {
		return title
	}
	return strings.TrimPrefix(title, "mcp_"+segments[1]+"_")
}

func toolName(title string) string {
	for {
		next := title
		for _, rule := range toolNameRules {
			if strings.HasPrefix(next, rule.prefix) {
				next = rule.apply(next)
				break
			}
		}
		if next == title {
			return title
		}
		title = next
	}
}

func ToolDisplayName(title string) string {
	suffix := ""
	if idx := strings.LastIndexByte(title, ' '); idx > 0 && strings.ContainsAny(title[idx+1:], "/:.") {
		suffix = title[idx:]
		title = title[:idx]
	}
	return toolName(title) + suffix
}

func ToolArgsLine(rawInput any) string {
	payload := rawInputMap(rawInput)
	if len(payload) == 0 {
		return ""
	}
	for _, key := range toolArgKeys {
		value, ok := payload[key]
		if !ok {
			continue
		}
		if text := toolArgValue(value); text != "" {
			return text
		}
	}
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		text := toolArgValue(payload[key])
		if text == "" {
			continue
		}
		parts = append(parts, key+"="+text)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

// rawInputMap is a tool's arguments. agy wraps those of the harness's tools
// in the name of the server and the tool, which the title has already.
func rawInputMap(rawInput any) map[string]any {
	payload := inputMap(rawInput)
	if _, wrapped := payload["ToolName"]; !wrapped {
		return payload
	}
	switch inner := payload["Arguments"].(type) {
	case map[string]any:
		return inner
	case string:
		return decodeArgMap([]byte(inner))
	}
	return payload
}

func inputMap(rawInput any) map[string]any {
	switch value := rawInput.(type) {
	case nil:
		return nil
	case json.RawMessage:
		return decodeArgMap(value)
	case []byte:
		return decodeArgMap(value)
	case map[string]any:
		return value
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil
		}
		return decodeArgMap(encoded)
	}
}

func decodeArgMap(raw []byte) map[string]any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	return payload
}

func toolArgValue(value any) string {
	var text string
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		text = typed
	case json.Number:
		text = typed.String()
	case float64, bool:
		text = fmt.Sprint(typed)
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		text = string(encoded)
	}
	text = strings.ReplaceAll(text, "\r\n", " ")
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "\t", " ")
	return strings.TrimSpace(text)
}

func ToolTitle(call ToolCall) string {
	if call.Title != "" {
		return call.Title
	}
	title := call.Name
	if title == "" {
		title = call.Kind
	}
	if title == "" {
		title = "tool"
	}
	if len(call.Locations) > 0 && call.Locations[0].Path != "" {
		title += " " + call.Locations[0].Path
		if line := call.Locations[0].Line; line != nil {
			title += fmt.Sprintf(":%d", *line)
		}
	}
	return title
}

func ToolBody(call ToolCall) string {
	parts := make([]string, 0, len(call.Content))
	for _, content := range call.Content {
		switch content.Type {
		case "diff":
			path := content.Path
			if path == "" {
				path = call.Title
			}
			if path != "" {
				parts = append(parts, path)
			}
			if content.NewText != "" {
				parts = append(parts, strings.TrimRight(content.NewText, "\n"))
			}
		default:
			if content.Content != nil && content.Content.Text != "" {
				parts = append(parts, content.Content.Text)
			}
		}
	}
	if len(parts) == 0 {
		if output := rawOutputText(call.RawOutput); output != "" {
			parts = append(parts, output)
		}
	}
	return strings.Join(parts, "\n")
}

func rawOutputText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	parts := make([]string, 0, 3)
	for _, key := range []string{"output", "stdout", "stderr", "text", "content"} {
		value, ok := payload[key].(string)
		if !ok || value == "" {
			continue
		}
		parts = appendUniquePart(parts, value)
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	pretty, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(pretty)
}

func appendUniquePart(parts []string, value string) []string {
	for i, kept := range parts {
		if kept == value || strings.Contains(kept, value) {
			return parts
		}
		if strings.Contains(value, kept) {
			parts[i] = value
			return parts
		}
	}
	return append(parts, value)
}

func mergeTool(dst *ToolCall, src ToolCall) {
	if src.ToolCallID != "" {
		dst.ToolCallID = src.ToolCallID
	}
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Name != "" {
		dst.Name = src.Name
	}
	if src.Kind != "" {
		dst.Kind = src.Kind
	}
	if src.Status != "" {
		dst.Status = src.Status
	}
	if len(src.Content) > 0 {
		dst.Content = src.Content
	}
	if len(src.Locations) > 0 {
		dst.Locations = src.Locations
	}
	if len(src.RawInput) > 0 {
		dst.RawInput = src.RawInput
	}
	if len(src.RawOutput) > 0 {
		dst.RawOutput = src.RawOutput
	}
}

func ToolTerminal(status string) bool {
	return status == acp.ToolStatusCompleted || status == acp.ToolStatusFailed
}

type ToolItem struct {
	chatBase
	call     ToolCall
	started  time.Time
	ended    time.Time
	expanded bool
	override *bool
	now      time.Time
}

func NewToolItem(c *Common, md *Markdown, model string, call ToolCall, expanded bool, now time.Time) *ToolItem {
	return &ToolItem{chatBase: newBase(c, md, model), call: call, expanded: expanded, now: now}
}

func (i *ToolItem) GroupRole() GroupRole {
	return RoleMember
}

func (i *ToolItem) Kind() string {
	return "tool"
}

func (i *ToolItem) Text() string {
	return ""
}

func (i *ToolItem) Tool() ToolCall {
	return i.call
}

func (i *ToolItem) Spinning() bool {
	return !ToolTerminal(i.call.Status)
}

func (i *ToolItem) Advance(now time.Time) {
	i.now = now
	i.Bump()
}

func (i *ToolItem) SetExpanded(expanded bool) {
	i.override = nil
	if i.expanded == expanded {
		return
	}
	i.expanded = expanded
	i.Bump()
}

func (i *ToolItem) Expanded() bool {
	if i.override != nil {
		return *i.override
	}
	return i.expanded
}

func (i *ToolItem) Toggle() bool {
	if !i.toggleable() {
		return false
	}
	expanded := !i.expanded
	i.override = &expanded
	i.expanded = expanded
	i.Bump()
	return true
}

func (i *ToolItem) toggleable() bool {
	remaining, clipped := i.overflow(i.cache.width)
	return i.expanded || remaining > 0 || clipped
}

// overflow reports how the collapsed block hides content at the given width:
// remaining counts body rows past the preview window and clipped flags a
// header or row truncated horizontally.
func (i *ToolItem) overflow(width int) (remaining int, clipped bool) {
	w := WidthOr(width)
	_, headerClipped := i.header(w)
	rows, limit, rowsClipped := i.bodyRows(toolBodyWidth(w))
	return max(len(rows)-limit, 0), headerClipped || rowsClipped
}

func toolBodyWidth(width int) int {
	return max(width-ansi.StringWidth(toolConnector), 1)
}

// header is the block's first line: a status dot, the tool name with its key
// argument in parentheses, and the duration once it has finished.
func (i *ToolItem) header(w int) (string, bool) {
	st := i.common.Styles
	head := i.icon() + " " + st.Tool.Title.Render(ToolDisplayName(ToolTitle(i.call)))
	if args := ToolArgsLine(i.call.RawInput); args != "" {
		head += st.Tool.Args.Render("(" + args + ")")
	}
	if i.final && !i.started.IsZero() && i.ended.After(i.started) {
		head += st.Base.Dim.Render(fmt.Sprintf(" · %.1fs", i.ended.Sub(i.started).Seconds()))
	}
	return Fit(head, w), ansi.StringWidth(head) > w
}

// bodyRows renders the tool output at the body width: a structured diff when
// the output is one, otherwise plain preview lines. limit is how many rows
// the collapsed block shows.
func (i *ToolItem) bodyRows(width int) (rows []string, limit int, clipped bool) {
	content := strings.TrimRight(ToolBody(i.call), "\n")
	if content == "" {
		return nil, 0, false
	}
	failed := i.call.Status == acp.ToolStatusFailed
	if files, ok := parseUnifiedDiff(content); ok && !failed {
		rows, clipped = i.diffRows(files, width)
		return rows, diffPreviewRows, clipped
	}
	style := i.common.Styles.Tool.Preview
	if failed {
		style = i.common.Styles.Base.Error
	}
	lines := strings.Split(content, "\n")
	for n, line := range lines {
		if n < toolPreviewLines && ansi.StringWidth(line) > width {
			clipped = true
		}
		if i.expanded {
			for _, part := range strings.Split(ansi.Wrap(line, width, ""), "\n") {
				rows = append(rows, style.Render(part))
			}
			continue
		}
		rows = append(rows, style.Render(Fit(line, width)))
	}
	return rows, toolPreviewLines, clipped
}

func (i *ToolItem) Render(width int) string {
	return i.render(width, func(w int) string {
		st := i.common.Styles
		header, headerClipped := i.header(w)
		lines := []string{header}
		body := toolBodyWidth(w)
		pad := strings.Repeat(" ", ansi.StringWidth(toolConnector))
		if i.expanded && headerClipped {
			for _, line := range strings.Split(ansi.Wrap(ToolArgsLine(i.call.RawInput), body, ""), "\n") {
				lines = append(lines, pad+st.Tool.Args.Render(line))
			}
		}
		rows, limit, rowsClipped := i.bodyRows(body)
		shown := rows
		if !i.expanded && len(shown) > limit {
			shown = shown[:limit]
		}
		for n, row := range shown {
			lead := pad
			if n == 0 {
				lead = st.Base.Dim.Render(toolConnector)
			}
			lines = append(lines, lead+row)
		}
		if !i.expanded {
			hint := ""
			if remaining := len(rows) - limit; remaining > 0 {
				more := "… " + plural(remaining, "more line", "more lines")
				hint = FirstFit(body, more+" (click or ctrl+o)", more)
			} else if headerClipped || rowsClipped {
				hint = FirstFit(body, "… (click or ctrl+o)", "… ctrl+o", "…")
			}
			if hint != "" {
				lines = append(lines, pad+st.Base.Dim.Render(Fit(hint, body)))
			}
		}
		return strings.Join(lines, "\n")
	})
}

// icon is the status dot: green once done, red on failure, a spinner while
// the call runs.
func (i *ToolItem) icon() string {
	st := i.common.Styles
	switch i.call.Status {
	case acp.ToolStatusCompleted:
		return st.Base.Success.Render("●")
	case acp.ToolStatusFailed:
		return st.Base.Error.Render("●")
	default:
		return st.Base.Accent.Render(i.common.spinner(i.now))
	}
}

// EndUnfinished marks a call whose result never arrived as failed.
func (i *ToolItem) EndUnfinished(at time.Time) {
	i.call.Status = acp.ToolStatusFailed
	i.ended = at
	i.SetFinal(true)
	i.Bump()
}

func (i *ToolItem) CanFinalize() bool {
	return ToolTerminal(i.call.Status)
}

func (i *ToolItem) Merge(call ToolCall) {
	mergeTool(&i.call, call)
	i.Bump()
}

func (i *ToolItem) Stamp(at time.Time) {
	i.SetFinal(ToolTerminal(i.call.Status))
	if i.started.IsZero() {
		i.started = at
	}
	if i.Final() && i.ended.IsZero() {
		i.ended = at
	}
	i.Bump()
}

func (i *ToolItem) Restore(call ToolCall) *ToolItem {
	i.call = call
	i.final = true
	i.Bump()
	return i
}

const (
	diffPreviewRows = 24
	diffTabWidth    = 4
	toolConnector   = "  ⎿  "
)

// diffLine is one row of a parsed unified diff. kind is ' ', '+' or '-', or
// '~' for the gap between two hunks.
type diffLine struct {
	kind     byte
	old, new int
	text     string
}

type fileDiff struct {
	path           string
	created        bool
	added, removed int
	lines          []diffLine
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseUnifiedDiff reads the unified diffs edit tools and git return. Lines
// outside a file or hunk (index lines, trailing summaries) are ignored; ok is
// false when the text holds no hunk at all.
func parseUnifiedDiff(text string) ([]fileDiff, bool) {
	var files []fileDiff
	var current *fileDiff
	oldLine, newLine, inHunk := 0, 0, false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files = append(files, fileDiff{})
			current, inHunk = &files[len(files)-1], false
			if idx := strings.LastIndex(line, " b/"); idx > 0 {
				current.path = line[idx+3:]
			}
		case strings.HasPrefix(line, "--- ") && !inHunk:
			if current == nil || len(current.lines) > 0 {
				files = append(files, fileDiff{})
				current = &files[len(files)-1]
			}
			current.created = strings.TrimSpace(line[4:]) == "/dev/null"
		case strings.HasPrefix(line, "+++ ") && current != nil && !inHunk:
			if path := strings.TrimPrefix(strings.TrimSpace(line[4:]), "b/"); path != "/dev/null" {
				current.path = path
			}
		case current != nil && hunkHeader.MatchString(line):
			match := hunkHeader.FindStringSubmatch(line)
			oldStart, oldErr := strconv.Atoi(match[1])
			newStart, newErr := strconv.Atoi(match[2])
			if oldErr != nil || newErr != nil {
				inHunk = false
				continue
			}
			oldLine, newLine = oldStart, newStart
			if len(current.lines) > 0 {
				current.lines = append(current.lines, diffLine{kind: '~'})
			}
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			current.lines = append(current.lines, diffLine{kind: '+', new: newLine, text: line[1:]})
			current.added++
			newLine++
		case inHunk && strings.HasPrefix(line, "-"):
			current.lines = append(current.lines, diffLine{kind: '-', old: oldLine, text: line[1:]})
			current.removed++
			oldLine++
		case inHunk && strings.HasPrefix(line, " "):
			current.lines = append(current.lines, diffLine{kind: ' ', old: oldLine, new: newLine, text: line[1:]})
			oldLine++
			newLine++
		case inHunk && strings.HasPrefix(line, `\`):
		default:
			inHunk = false
		}
	}
	files = slices.DeleteFunc(files, func(f fileDiff) bool { return len(f.lines) == 0 })
	return files, len(files) > 0
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// diffSummary is the one-line account above a file's rows.
func diffSummary(f fileDiff, path string) string {
	if f.created {
		return "Created " + path + " with " + plural(f.added, "line", "lines")
	}
	return "Updated " + path + " with " + plural(f.added, "addition", "additions") + " and " + plural(f.removed, "removal", "removals")
}

// displayPath shortens a diff path to the working directory, then home.
func (i *ToolItem) displayPath(path string) string {
	if cwd := i.common.Cwd; cwd != "" {
		if rel, ok := strings.CutPrefix(path, strings.TrimSuffix(cwd, "/")+"/"); ok {
			return rel
		}
	}
	return ShortenHome(path, i.common.Home)
}

// diffRows renders parsed diffs as numbered rows: additions and removals on a
// tinted background with their sign, context dimmed, hunks separated by ⋮.
// Collapsed rows are clipped to width; expanded rows wrap under their text.
func (i *ToolItem) diffRows(files []fileDiff, width int) (rows []string, clipped bool) {
	st := i.common.Styles
	for _, f := range files {
		rows = append(rows, st.Base.Text.Render(Fit(diffSummary(f, i.displayPath(f.path)), width)))
		numberWidth := 1
		for _, line := range f.lines {
			numberWidth = max(numberWidth, len(strconv.Itoa(max(line.old, line.new))))
		}
		texts := make([]string, len(f.lines))
		for n, line := range f.lines {
			texts[n] = strings.ReplaceAll(line.text, "\t", strings.Repeat(" ", diffTabWidth))
		}
		highlighted := highlightLines(f.path, texts)
		textWidth := max(width-numberWidth-3, 1)
		for n, line := range f.lines {
			if line.kind == '~' {
				rows = append(rows, st.Diff.LineNo.Render(fmt.Sprintf("%*s", numberWidth, "⋮")))
				continue
			}
			number, sign, signStyle, fill := line.new, " ", st.Diff.Context, lipgloss.Style{}
			switch line.kind {
			case '+':
				sign, signStyle, fill = "+", st.Diff.Added, st.Diff.AddedBg
			case '-':
				number, sign, signStyle, fill = line.old, "-", st.Diff.Removed, st.Diff.RemovedBg
			}
			content := []string{highlighted[n]}
			if ansi.StringWidth(texts[n]) > textWidth {
				clipped = true
			}
			if i.expanded {
				content = strings.Split(ansi.Wrap(highlighted[n], textWidth, ""), "\n")
			}
			for k, part := range content {
				lead := st.Diff.LineNo.Render(fmt.Sprintf("%*d", numberWidth, number)) + " " + signStyle.Render(sign) + " "
				if k > 0 {
					lead = strings.Repeat(" ", numberWidth+3)
				}
				row := lead + part
				if line.kind == ' ' {
					rows = append(rows, Fit(row, width))
				} else {
					rows = append(rows, FillLine(row, fill, width))
				}
			}
		}
	}
	return rows, clipped
}

// highlightLines syntax-highlights lines as one stream, lexed by the file
// name, and returns them split back per line. Unknown languages stay plain.
func highlightLines(path string, lines []string) []string {
	out := slices.Clone(lines)
	lexer := lexers.Match(filepath.Base(path))
	if lexer == nil {
		return out
	}
	tokens, err := chroma.Coalesce(lexer).Tokenise(nil, strings.Join(lines, "\n"))
	if err != nil {
		return out
	}
	current, row := "", 0
	flush := func() {
		if row < len(out) {
			out[row] = current
		}
		current = ""
		row++
	}
	for _, token := range tokens.Tokens() {
		style, plain := syntaxStyle(token.Type)
		for k, part := range strings.Split(token.Value, "\n") {
			if k > 0 {
				flush()
			}
			switch {
			case part == "":
			case plain:
				current += part
			default:
				current += style.Render(part)
			}
		}
	}
	if row < len(out) {
		flush()
	}
	return out
}

// syntaxStyle maps a token onto the shared syntax palette; plain is true for
// tokens rendered in the row's default color.
func syntaxStyle(t chroma.TokenType) (lipgloss.Style, bool) {
	color := func(hex string) (lipgloss.Style, bool) {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)), false
	}
	switch {
	case t.InCategory(chroma.Comment):
		s, _ := color(HexCodeComment)
		return s.Italic(true), false
	case t == chroma.KeywordType || t.InSubCategory(chroma.NameBuiltin) || t == chroma.NameClass:
		return color(HexCodeType)
	case t.InCategory(chroma.Keyword):
		return color(HexCodeKeyword)
	case t.InSubCategory(chroma.NameFunction):
		return color(HexCodeFunc)
	case t.InSubCategory(chroma.LiteralString):
		return color(HexCodeString)
	case t.InSubCategory(chroma.LiteralNumber) || t == chroma.NameConstant:
		return color(HexCodeNumber)
	}
	return lipgloss.Style{}, true
}

// workerTailRows is how much of a running worker's transcript a collapsed
// block shows: enough to follow along without pushing the rest off screen.
const workerTailRows = 12

// workerMaxRows is how much of it an expanded block shows. A long run makes
// thousands of rows, and laying those out on every frame stalls the screen.
const workerMaxRows = 200

// WorkerItem is one worker run shown live: its reasoning, text and tool calls
// rendered by a nested transcript with the same blocks as the main one.
type WorkerItem struct {
	chatBase
	worker   string
	label    string
	inner    *Chat
	tools    int
	summary  string
	done     bool
	failed   bool
	started  time.Time
	ended    time.Time
	now      time.Time
	expanded bool
}

func NewWorkerItem(c *Common, md *Markdown, model string, activity workerActivityData, expanded, hideThinking bool, at time.Time) *WorkerItem {
	inner := NewChat(c)
	inner.SetGap(0)
	inner.SetOptions(expanded, hideThinking)
	return &WorkerItem{chatBase: newBase(c, md, model), worker: activity.Worker, label: activity.Label, inner: inner, started: at, now: at, expanded: expanded}
}

func (i *WorkerItem) Kind() string {
	return "worker"
}

func (i *WorkerItem) Text() string {
	return i.label + "\n" + i.summary
}

// Apply adds one worker step to the nested transcript.
func (i *WorkerItem) Apply(activity workerActivityData, at time.Time) {
	i.now = at
	i.inner.SetNow(at)
	switch {
	case activity.Done:
		i.done, i.failed, i.summary, i.ended = true, activity.Failed, activity.Summary, at
		i.inner.FinishTurn()
		i.SetFinal(true)
	case activity.Kind == "thinking":
		i.inner.AppendThinking(activity.Text)
	case activity.Kind == "text":
		i.inner.PushAssistant(activity.Text)
	case activity.Kind == "tool":
		i.tools++
		i.inner.ApplyTool(ToolCall{ToolCallID: activity.ID, Title: activity.Name, Status: acp.ToolStatusInProgress, RawInput: rawArgs(activity.Text)}, at)
	case activity.Kind == "result":
		status := acp.ToolStatusCompleted
		if activity.Failed {
			status = acp.ToolStatusFailed
		}
		output, err := json.Marshal(activity.Text)
		if err != nil {
			return
		}
		i.inner.ApplyTool(ToolCall{ToolCallID: activity.ID, Status: status, RawOutput: output}, at)
	}
	i.inner.RevealAll()
	i.Bump()
}

// rawArgs keeps a model's tool arguments when they are a JSON object, so the
// header can show the key argument; anything else is dropped.
func rawArgs(text string) json.RawMessage {
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimSpace(text), "{") {
		return nil
	}
	return json.RawMessage(text)
}

// EndUnfinished ends a worker that never said how it ended.
func (i *WorkerItem) EndUnfinished(at time.Time) {
	i.inner.EndUnfinished(at)
	i.Apply(workerActivityData{Done: true, Failed: true, Summary: "ended without a result"}, at)
}

func (i *WorkerItem) CanFinalize() bool {
	return i.done
}

func (i *WorkerItem) Spinning() bool {
	return !i.done
}

func (i *WorkerItem) Advance(now time.Time) {
	i.now = now
	i.inner.Advance(now)
	i.Bump()
}

func (i *WorkerItem) SetExpanded(expanded bool) {
	if i.expanded == expanded {
		return
	}
	i.expanded = expanded
	i.inner.SetOptions(expanded, i.inner.hideThink)
	i.Bump()
}

func (i *WorkerItem) Toggle() bool {
	i.SetExpanded(!i.expanded)
	return true
}

func (i *WorkerItem) Render(width int) string {
	return i.render(width, func(w int) string {
		st := i.common.Styles
		icon := st.Base.Accent.Render(i.common.spinner(i.now))
		if i.done {
			icon = st.Base.Success.Render("●")
			if i.failed {
				icon = st.Base.Error.Render("●")
			}
		}
		end := i.now
		if i.done {
			end = i.ended
		}
		stats := fmt.Sprintf(" · %s · %.0fs", plural(i.tools, "tool use", "tool uses"), max(end.Sub(i.started), 0).Seconds())
		lines := []string{Fit(icon+" "+st.Tool.Title.Render(i.label)+st.Base.Dim.Render(stats), w)}
		body := toolBodyWidth(w)
		pad := strings.Repeat(" ", ansi.StringWidth(toolConnector))
		var rows []string
		if i.expanded || !i.done {
			limit, note := workerTailRows, "… earlier lines (click or ctrl+o)"
			if i.expanded {
				limit, note = workerMaxRows, fmt.Sprintf("… only the last %d lines are shown; the worker's log in workflow-logs has all", workerMaxRows)
			}
			tail, more := i.inner.TailRows(body+Gutter, limit)
			rows = make([]string, 0, len(tail)+3)
			if more {
				rows = append(rows, st.Base.Dim.Render(Fit(note, body)))
			}
			for _, row := range tail {
				rows = append(rows, strings.TrimPrefix(row, strings.Repeat(" ", Gutter)))
			}
		}
		if i.done {
			summary := st.Tool.Preview
			if i.failed {
				summary = st.Base.Error
			}
			rows = append(rows, summary.Render(Fit(i.summary, body)))
			if !i.expanded && i.inner.Len() > 0 {
				rows = append(rows, st.Base.Dim.Render(Fit("… (click or ctrl+o)", body)))
			}
		}
		for n, row := range rows {
			lead := pad
			if n == 0 {
				lead = st.Base.Dim.Render(toolConnector)
			}
			lines = append(lines, lead+row)
		}
		return strings.Join(lines, "\n")
	})
}
