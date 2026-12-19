package app

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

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
