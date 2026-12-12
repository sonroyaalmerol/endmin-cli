package webui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxToolTitle     = 160
	maxToolCommand   = 60
	maxToolErrorLine = 100
)

var (
	toolPathKeys    = []string{"path", "file_path", "filePath", "filepath", "file", "filename", "target_file", "dir", "directory"}
	toolCommandKeys = []string{"command", "cmd", "script"}
	toolPatternKeys = []string{"pattern", "query", "regex", "glob"}
	toolURLKeys     = []string{"url"}
	toolExitPattern = regexp.MustCompile(`(?i)exit (?:code|status):?\s*(-?\d+)`)
)

func clipRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit-1]) + "…"
}

func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}

func firstSentence(text string, limit int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	cut := len(text)
	for _, separator := range []string{"\n", ". ", "? ", "! "} {
		if index := strings.Index(text, separator); index >= 0 && index < cut {
			cut = index
		}
	}
	text = strings.TrimSpace(text[:cut])
	text = strings.TrimRight(text, ".")
	text = strings.TrimSpace(text)
	return clipRunes(text, limit)
}

func humanize(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "_", " ")
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	runes := []rune(name)
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}

func lowerFirst(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	return strings.ToLower(string(runes[0])) + string(runes[1:])
}

func canonicalToolOp(name string) string {
	op := strings.ToLower(strings.TrimSpace(name))
	op = strings.TrimPrefix(op, "mcp_")
	for _, prefix := range []string{"workflow_", "mwp_"} {
		op = strings.TrimPrefix(op, prefix)
	}
	return op
}

func asArgsMap(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		return typed, true
	case string:
		var decoded map[string]any
		if err := json.Unmarshal([]byte(typed), &decoded); err != nil {
			return nil, false
		}
		return decoded, true
	default:
		return nil, false
	}
}

func toolEnvelope(value toolCallData) (server, name string, args map[string]any) {
	args = map[string]any{}
	if len(value.RawInput) > 0 {
		var payload map[string]any
		if err := json.Unmarshal(value.RawInput, &payload); err == nil {
			args = payload
			if nested, ok := payload["arguments"]; ok {
				if decoded, ok := asArgsMap(nested); ok {
					args = decoded
				}
				if text, ok := payload["server"].(string); ok {
					server = strings.TrimSpace(text)
				}
				if text, ok := payload["tool"].(string); ok {
					name = strings.TrimSpace(text)
				}
			}
		}
	}
	if name == "" {
		name = strings.TrimSpace(value.Name)
	}
	if name == "" {
		title := strings.TrimSpace(value.Title)
		lower := strings.ToLower(title)
		if strings.HasPrefix(lower, "mcp_") {
			rest := title[len("mcp_"):]
			if index := strings.Index(rest, "_"); index >= 0 {
				if server == "" {
					server = rest[:index]
				}
				name = rest[index+1:]
			} else {
				name = rest
			}
		}
	}
	if name == "" {
		name = strings.TrimSpace(value.Title)
	}
	if server != "" {
		prefix := strings.ToLower(server) + "_"
		if strings.HasPrefix(strings.ToLower(name), prefix) {
			name = name[len(prefix):]
		}
	}
	return server, name, args
}

func toolArgs(value toolCallData) (string, map[string]any) {
	_, name, args := toolEnvelope(value)
	return strings.ToLower(strings.TrimSpace(name)), args
}

func argString(args map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := args[key]
		if !ok {
			continue
		}
		text, ok := value.(string)
		if !ok {
			continue
		}
		if strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func argInt(args map[string]any, key string) (int, bool) {
	value, ok := args[key]
	if !ok {
		return 0, false
	}
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return int(parsed), true
		}
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func toolLineRange(args map[string]any) string {
	offset, hasOffset := argInt(args, "offset")
	limit, hasLimit := argInt(args, "limit")
	if !hasOffset && !hasLimit {
		return ""
	}
	start := offset
	if start <= 0 {
		start = 1
	}
	if hasLimit && limit > 0 {
		return fmt.Sprintf(" (lines %d–%d)", start, start+limit-1)
	}
	return fmt.Sprintf(" (from line %d)", start)
}

func humanToolTitle(value toolCallData) string {
	title := strings.TrimSpace(value.Title)
	if title == "" {
		return ""
	}
	if strings.Contains(title, "_") {
		return ""
	}
	if !strings.Contains(title, " ") {
		return ""
	}
	return clipRunes(title, maxToolTitle)
}

func kindVerb(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "read":
		return "read"
	case "edit", "move":
		return "edit"
	case "delete":
		return "delete"
	case "search":
		return "search"
	case "execute":
		return "run"
	case "fetch":
		return "fetch"
	case "think":
		return "think"
	default:
		return ""
	}
}

func describeByKind(value toolCallData, path, command, pattern, url string) (string, string, bool) {
	verb := kindVerb(value.Kind)
	if verb == "" {
		return "", "", false
	}
	human := humanToolTitle(value)
	switch verb {
	case "read":
		if path != "" {
			return verb, clipRunes("Read "+path, maxToolTitle), true
		}
	case "edit":
		if path != "" {
			return verb, clipRunes("Edited "+path, maxToolTitle), true
		}
	case "delete":
		if path != "" {
			return verb, clipRunes("Deleted "+path, maxToolTitle), true
		}
	case "search":
		if pattern != "" {
			title := "Searched for `" + pattern + "`"
			if path != "" {
				title += " in " + path
			}
			return verb, clipRunes(title, maxToolTitle), true
		}
	case "run":
		if command != "" {
			return verb, "Ran `" + clipRunes(firstLine(command), maxToolCommand) + "`", true
		}
	case "fetch":
		if url != "" {
			return verb, clipRunes("Fetched "+url, maxToolTitle), true
		}
	}
	if human != "" {
		return verb, human, true
	}
	switch verb {
	case "read":
		return verb, "Read a file", true
	case "edit":
		return verb, "Edited a file", true
	case "delete":
		return verb, "Deleted a file", true
	case "search":
		return verb, "Searched", true
	case "run":
		return verb, "Ran a command", true
	case "fetch":
		return verb, "Fetched a URL", true
	case "think":
		return verb, "Thought about the problem", true
	}
	return "", "", false
}

func describeTool(value toolCallData) (string, string) {
	server, name, args := toolEnvelope(value)
	raw := strings.ToLower(strings.TrimSpace(name))
	op := canonicalToolOp(raw)
	path := argString(args, toolPathKeys...)
	command := argString(args, toolCommandKeys...)
	if command == "" {
		command = toolCommand(value.RawInput)
	}
	pattern := argString(args, toolPatternKeys...)
	url := argString(args, toolURLKeys...)
	isWorkflow := strings.EqualFold(server, "workflow") || strings.HasPrefix(raw, "workflow_") || strings.HasPrefix(raw, "mwp_")

	switch op {
	case "read", "read_file", "view", "cat", "open":
		if path == "" {
			if location := flowToolLocations(value); location != "" {
				path = strings.Split(location, "\n")[0]
			}
		}
		if path == "" {
			if verb, title, ok := describeByKind(value, path, command, pattern, url); ok {
				return verb, title
			}
			return "read", "Read a file"
		}
		return "read", clipRunes("Read "+path+toolLineRange(args), maxToolTitle)
	case "ls", "list", "list_dir", "list_directory", "list_files":
		if path == "" {
			path = "."
		}
		return "list", clipRunes("Listed "+path, maxToolTitle)
	case "grep", "grep_search", "search", "rg", "find", "glob", "codebase_search":
		if pattern == "" && path != "" {
			return "search", clipRunes("Searched in "+path, maxToolTitle)
		}
		title := "Searched for `" + pattern + "`"
		if path != "" && path != "." {
			title += " in " + path
		}
		return "search", clipRunes(title, maxToolTitle)
	case "bash", "shell", "exec", "run", "terminal", "run_command":
		if command == "" {
			if verb, title, ok := describeByKind(value, path, command, pattern, url); ok {
				return verb, title
			}
			return "run", "Ran a command"
		}
		return "run", "Ran `" + clipRunes(firstLine(command), maxToolCommand) + "`"
	case "edit", "edit_file", "str_replace", "apply_patch", "multi_edit", "patch":
		if path == "" {
			return "edit", "Edited a file"
		}
		return "edit", clipRunes("Edited "+path, maxToolTitle)
	case "write", "create", "write_file":
		if path == "" {
			return "write", "Wrote a file"
		}
		return "write", clipRunes("Wrote "+path, maxToolTitle)
	case "delete", "delete_file", "rm", "remove":
		if path == "" {
			return "delete", "Deleted a file"
		}
		return "delete", clipRunes("Deleted "+path, maxToolTitle)
	case "fetch", "web_fetch", "http_get", "fetch_content":
		if url == "" {
			return "fetch", "Fetched a URL"
		}
		return "fetch", clipRunes("Fetched "+url, maxToolTitle)
	case "web_search", "search_web":
		if pattern == "" {
			return "web", "Searched the web"
		}
		return "web", clipRunes("Searched the web for \""+pattern+"\"", maxToolTitle)
	case "handoff":
		outcome := argString(args, "outcome", "verdict")
		if outcome == "" {
			return "workflow", "Handed off the stage"
		}
		return "workflow", clipRunes("Handed off the stage (outcome: "+outcome+")", maxToolTitle)
	}
	if isWorkflow {
		label := humanize(op)
		if label == "" {
			label = humanize(name)
		}
		return "workflow", clipRunes("Workflow: "+label, maxToolTitle)
	}
	if verb, title, ok := describeByKind(value, path, command, pattern, url); ok {
		return verb, title
	}
	if human := humanToolTitle(value); human != "" {
		verb := kindVerb(value.Kind)
		if verb == "" {
			verb = "tool"
		}
		return verb, human
	}
	label := humanize(op)
	if label == "" {
		label = humanize(name)
	}
	if server != "" {
		return "mcp", clipRunes("Called "+server+" › "+label, maxToolTitle)
	}
	if label != "" {
		return "tool", clipRunes("Called "+label, maxToolTitle)
	}
	return "tool", "Called a tool"
}

func toolContentText(value toolCallData) string {
	parts := make([]string, 0, len(value.Content))
	for _, content := range value.Content {
		if content.Content != nil && content.Content.Text != "" {
			parts = append(parts, content.Content.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func rawExitCode(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return int(parsed), true
		}
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func toolExitCode(value toolCallData) (int, bool) {
	if len(value.RawOutput) > 0 {
		var payload map[string]any
		if err := json.Unmarshal(value.RawOutput, &payload); err == nil {
			for _, key := range []string{"exitCode", "exit_code", "code", "status"} {
				if code, ok := rawExitCode(payload[key]); ok {
					return code, true
				}
			}
		}
	}
	text := toolOutput(value.RawOutput) + "\n" + toolContentText(value)
	if match := toolExitPattern.FindStringSubmatch(text); match != nil {
		if code, err := strconv.Atoi(match[1]); err == nil {
			return code, true
		}
	}
	return 0, false
}

func toolErrorLine(value toolCallData) string {
	if len(value.RawOutput) > 0 {
		var payload map[string]any
		if err := json.Unmarshal(value.RawOutput, &payload); err == nil {
			for _, key := range []string{"error", "stderr", "output", "stdout", "message"} {
				text, ok := payload[key].(string)
				if !ok {
					continue
				}
				if line := firstLine(text); line != "" {
					return clipRunes(line, maxToolErrorLine)
				}
			}
		} else if line := firstLine(string(value.RawOutput)); line != "" {
			return clipRunes(line, maxToolErrorLine)
		}
	}
	if line := firstLine(toolContentText(value)); line != "" {
		return clipRunes(line, maxToolErrorLine)
	}
	return ""
}

func toolOutcome(value toolCallData, verb string) (string, bool) {
	status := flowToolStatus(value.Status)
	switch status {
	case "running":
		return "", false
	case "failed":
		outcome := "failed"
		if code, ok := toolExitCode(value); ok {
			outcome += " (exit " + strconv.Itoa(code) + ")"
		}
		if line := toolErrorLine(value); line != "" {
			outcome += ": " + line
		}
		return outcome, true
	case "ok":
		if verb == "run" {
			if code, ok := toolExitCode(value); ok {
				if code == 0 {
					return "ok (exit 0)", false
				}
				outcome := "failed (exit " + strconv.Itoa(code) + ")"
				if line := toolErrorLine(value); line != "" {
					outcome += ": " + line
				}
				return outcome, true
			}
		}
		return "ok", false
	default:
		return status, false
	}
}
