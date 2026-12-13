package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func bgCodes(bg lipgloss.Style) (string, string) {
	background := bg.GetBackground()
	if background == nil {
		return "", ""
	}
	rendered := lipgloss.NewStyle().Background(background).Render(" ")
	idx := strings.Index(rendered, " ")
	if idx < 0 {
		return "", ""
	}
	return rendered[:idx], rendered[idx+1:]
}

func fillLine(line string, bg lipgloss.Style, width int) string {
	if width <= 0 {
		return line
	}
	line = ansi.Truncate(line, width, "")
	prefix, suffix := bgCodes(bg)
	if prefix == "" {
		return line + strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+prefix)
	line = strings.ReplaceAll(line, "\x1b[m", "\x1b[m"+prefix)
	padding := width - ansi.StringWidth(line)
	if padding < 0 {
		line = ansi.Truncate(line, width, "")
		padding = width - ansi.StringWidth(line)
	}
	return prefix + line + strings.Repeat(" ", max(padding, 0)) + suffix
}

func fillBlock(text string, bg lipgloss.Style, width int) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = fillLine(lines[i], bg, width)
	}
	return strings.Join(lines, "\n")
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func spinnerFrame(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/80) % len(spinnerFrames)
	if idx < 0 {
		idx += len(spinnerFrames)
	}
	return spinnerFrames[idx]
}

var toolArgKeys = []string{"path", "file_path", "command", "cmd", "query", "pattern", "url", "prompt", "name"}

func toolDisplayName(title string) string {
	suffix := ""
	if idx := strings.LastIndexByte(title, ' '); idx > 0 && strings.ContainsAny(title[idx+1:], "/:.") {
		suffix = title[idx:]
		title = title[:idx]
	}
	return humanizeToolName(title) + suffix
}

func humanizeToolName(title string) string {
	if strings.HasPrefix(title, "Run ") {
		rest := strings.TrimPrefix(title, "Run ")
		if rest != "" && !strings.Contains(rest, " ") {
			title = rest
		}
	}
	if strings.HasPrefix(title, "mcp_") {
		segments := strings.Split(title, "_")
		if len(segments) > 2 {
			title = strings.TrimPrefix(title, "mcp_"+segments[1]+"_")
		}
	}
	return title
}

func toolArgsLine(rawInput any) string {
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
			return "  " + text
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
	return "  " + strings.Join(parts, " ")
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
