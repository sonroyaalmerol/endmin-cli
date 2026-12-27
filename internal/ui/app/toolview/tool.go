package toolview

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
	if paths := editedPaths(payload["edits"]); len(paths) > 0 {
		return strings.Join(paths, ", ")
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

func editedPaths(value any) []string {
	edits, _ := value.([]any)
	var paths []string
	for _, item := range edits {
		one, _ := item.(map[string]any)
		if path := toolArgValue(one["path"]); path != "" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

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

func MergeTool(dst *ToolCall, src ToolCall) {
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

type DiffLine struct {
	Kind     byte
	Old, New int
	Text     string
}

type FileDiff struct {
	Path           string
	Created        bool
	Added, Removed int
	Lines          []DiffLine
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

func ParseUnifiedDiff(text string) ([]FileDiff, bool) {
	var files []FileDiff
	var current *FileDiff
	oldLine, newLine, inHunk := 0, 0, false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files = append(files, FileDiff{})
			current, inHunk = &files[len(files)-1], false
			if idx := strings.LastIndex(line, " b/"); idx > 0 {
				current.Path = line[idx+3:]
			}
		case strings.HasPrefix(line, "--- ") && !inHunk:
			if current == nil || len(current.Lines) > 0 {
				files = append(files, FileDiff{})
				current = &files[len(files)-1]
			}
			current.Created = strings.TrimSpace(line[4:]) == "/dev/null"
		case strings.HasPrefix(line, "+++ ") && current != nil && !inHunk:
			if path := strings.TrimPrefix(strings.TrimSpace(line[4:]), "b/"); path != "/dev/null" {
				current.Path = path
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
			if len(current.Lines) > 0 {
				current.Lines = append(current.Lines, DiffLine{Kind: '~'})
			}
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			current.Lines = append(current.Lines, DiffLine{Kind: '+', New: newLine, Text: line[1:]})
			current.Added++
			newLine++
		case inHunk && strings.HasPrefix(line, "-"):
			current.Lines = append(current.Lines, DiffLine{Kind: '-', Old: oldLine, Text: line[1:]})
			current.Removed++
			oldLine++
		case inHunk && strings.HasPrefix(line, " "):
			current.Lines = append(current.Lines, DiffLine{Kind: ' ', Old: oldLine, New: newLine, Text: line[1:]})
			oldLine++
			newLine++
		case inHunk && strings.HasPrefix(line, `\`):
		default:
			inHunk = false
		}
	}
	files = slices.DeleteFunc(files, func(f FileDiff) bool { return len(f.Lines) == 0 })
	return files, len(files) > 0
}

func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func DiffSummary(f FileDiff, path string) string {
	if f.Created {
		return "Created " + path + " with " + Plural(f.Added, "line", "lines")
	}
	return "Updated " + path + " with " + Plural(f.Added, "addition", "additions") + " and " + Plural(f.Removed, "removal", "removals")
}
