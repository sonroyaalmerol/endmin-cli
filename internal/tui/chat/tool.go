package chat

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/anim"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

const toolPreviewLines = 5

var toolArgKeys = []string{"path", "file_path", "command", "cmd", "query", "pattern", "url", "prompt", "name", "job"}

type toolNameRule struct {
	prefix string
	apply  func(string) string
}

var toolNameRules = []toolNameRule{
	{prefix: "Run ", apply: stripRunPrefix},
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

func rawInputMap(rawInput any) map[string]any {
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
	base
	call     ToolCall
	started  time.Time
	ended    time.Time
	expanded bool
	override *bool
	now      time.Time
}

func NewToolItem(c *common.Common, md *common.Markdown, model string, call ToolCall, expanded bool, now time.Time) *ToolItem {
	return &ToolItem{base: newBase(c, md, model), call: call, expanded: expanded, now: now}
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

// overflow reports how the collapsed preview hides content at the given width.
// remaining counts body lines past the preview window while clipped flags text
// that is truncated horizontally, either in the args line or in a preview line.
func (i *ToolItem) overflow(width int) (remaining int, clipped bool) {
	body := max(common.WidthOr(width)-styles.Indent, 1)
	if args := ToolArgsLine(i.call.RawInput); args != "" && ansi.StringWidth(args) > body {
		clipped = true
	}
	content := ToolBody(i.call)
	if content == "" {
		return remaining, clipped
	}
	rawLines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	remaining = max(len(rawLines)-toolPreviewLines, 0)
	for _, line := range rawLines[:min(len(rawLines), toolPreviewLines)] {
		if ansi.StringWidth(line) > body {
			clipped = true
			break
		}
	}
	return remaining, clipped
}

func (i *ToolItem) toggleable() bool {
	remaining, clipped := i.overflow(i.cache.width)
	return i.expanded || remaining > 0 || clipped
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

func (i *ToolItem) Render(width int) string {
	return i.render(width, func(w int) string {
		st := i.common.Styles
		header := i.icon() + " " + st.Tool.Title.Render(ToolDisplayName(ToolTitle(i.call)))
		if i.final && !i.started.IsZero() && i.ended.After(i.started) {
			header += st.Base.Dim.Render(fmt.Sprintf(" · %.1fs", i.ended.Sub(i.started).Seconds()))
		}
		lines := []string{common.Fit(header, w)}
		body := max(w-styles.Indent, 1)
		remaining, clipped := i.overflow(w)
		if args := ToolArgsLine(i.call.RawInput); args != "" {
			if i.expanded {
				for _, line := range strings.Split(ansi.Wrap(args, body, ""), "\n") {
					lines = append(lines, common.Indent(st.Tool.Args.Render(common.Fit(line, body)), styles.Indent))
				}
			} else {
				lines = append(lines, common.Indent(st.Tool.Args.Render(common.Fit(args, body)), styles.Indent))
			}
		}
		if content := ToolBody(i.call); content != "" {
			bodyStyle := st.Tool.Preview
			if i.call.Status == acp.ToolStatusFailed {
				bodyStyle = st.Base.Error
			}
			text := strings.TrimRight(content, "\n")
			var bodyLines []string
			if i.expanded {
				bodyLines = strings.Split(ansi.Wrap(text, body, ""), "\n")
			} else {
				bodyLines = strings.Split(text, "\n")
				if len(bodyLines) > toolPreviewLines {
					bodyLines = bodyLines[:toolPreviewLines]
				}
			}
			for _, line := range bodyLines {
				lines = append(lines, common.Indent(bodyStyle.Render(common.Fit(line, body)), styles.Indent))
			}
		}
		lines = append(lines, i.hintLines(remaining, clipped, body)...)
		return strings.Join(lines, "\n")
	})
}

// hintLines renders the collapsed hint that tells the user a block can expand,
// either because more lines are hidden or because the preview is clipped.
func (i *ToolItem) hintLines(remaining int, clipped bool, body int) []string {
	if i.expanded {
		return nil
	}
	if remaining > 0 {
		hint := fmt.Sprintf("… %d more lines", remaining)
		return []string{i.dimHint(common.FirstFit(body, hint+" (click or ctrl+o)", hint), body)}
	}
	if clipped {
		return []string{i.dimHint(common.FirstFit(body, "… (click or ctrl+o)", "… ctrl+o", "…"), body)}
	}
	return nil
}

func (i *ToolItem) dimHint(text string, body int) string {
	return common.Indent(i.common.Styles.Base.Dim.Render(common.Fit(text, body)), styles.Indent)
}

func (i *ToolItem) Panel() lipgloss.Style {
	return i.common.Styles.Tool.Panel
}

func (i *ToolItem) icon() string {
	st := i.common.Styles
	switch i.call.Status {
	case acp.ToolStatusCompleted:
		return st.Base.Success.Render("✓")
	case acp.ToolStatusFailed:
		return st.Base.Error.Render("✗")
	default:
		return st.Base.Accent.Render(anim.Frame(i.now))
	}
}
