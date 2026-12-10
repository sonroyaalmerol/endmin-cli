package agyhost

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const (
	EventPreToolUse   = "pre-tool-use"
	EventSessionStart = "session-start"
	EventStop         = "stop"

	DecisionDeny     = "deny"
	DecisionContinue = "continue"

	HookReadLimit = 16 << 20

	HookLogFmt          = "endmin: hook: %s\n"
	HookUnknownEventFmt = "unknown event %q; expected %s, %s or %s"
	HookReadFmt         = "read the %s payload: %v; ignored"
	HookPayloadFmt      = "parse the %s payload: %v; ignored"
	HookNoToolFmt       = "the %s payload names no tool; the call is allowed"
	HookNoStateDirFmt   = "%v; no stage is enforced"
	HookSessionFileFmt  = "read session file %s: %v; no stage is enforced"
	HookWriteFmt        = "write the %s decision: %v"
	HookDenyLogFmt      = "denied: %s"
	HookContextFmt      = "workflow stage %s of run %s is active; continue it (re-read its stage contract) or call workflow_control stop."
	HookStoreDenyFmt    = "workflow run %s state could not be read: %v. Restore the run or delete %s to continue."
	HookStoreOpenFmt    = "workflow store %s could not be opened: %v. Fix the agent directory to continue."
	HookStoreCloseFmt   = "close the workflow store: %v"
	HookEngineDenyFmt   = "workflow stage gating is unavailable: %v. Fix %s to continue."
	HookNudgeSaveFmt    = "save the nudge count for session %s: %v"
	HookEmptyPayloadErr = "the payload is empty"
)

var hookToolNames = map[string]string{
	"read_file":                  "read",
	"view_file":                  "read",
	"read":                       "read",
	"write_file":                 "write",
	"write_to_file":              "write",
	"create_file":                "write",
	"replace":                    "edit",
	"edit_file":                  "edit",
	"replace_file_content":       "edit",
	"multi_replace_file_content": "edit",
	"edit":                       "edit",
	"run_shell_command":          "bash",
	"run_command":                "bash",
	"shell":                      "bash",
}

var ownToolNames = []string{"implement_worker", "workflow_handoff", "workflow_control", "workflow_read", "workflow_ls", "workflow_grep", "agy_worker", "workflow_start"}

var hookCallNameKeys = []string{"name", "toolName", "tool_name"}
var hookCallArgsKeys = []string{"args", "arguments", "input", "toolArgs", "parameters"}
var hookNameKeys = []string{"tool_name", "toolName", "name"}
var hookArgsKeys = []string{"tool_input", "toolInput", "args", "input", "toolArgs"}
var hookPathKeys = []string{"TargetFile", "AbsolutePath", "absolute_path", "absolutePath", "file_path", "path", "targetFile"}

type hookDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

type hookStep struct {
	SystemMessage hookSystemMessage `json:"systemMessage"`
}

type hookSystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

type hookContext struct {
	InjectSteps []hookStep `json:"injectSteps"`
}

type hookPayload struct {
	raw       map[string]json.RawMessage
	call      map[string]json.RawMessage
	Workspace string
	Failed    bool
}

func normalizeEvent(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return -1
	}, name)
}

func hookEvent(name string) (string, bool) {
	switch normalizeEvent(name) {
	case "pretooluse":
		return EventPreToolUse, true
	case "sessionstart":
		return EventSessionStart, true
	case "stop", "afteragent":
		return EventStop, true
	}
	return "", false
}

func readHookPayload(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, errors.New(HookEmptyPayloadErr)
	}
	return io.ReadAll(io.LimitReader(r, HookReadLimit))
}

func parseHookPayload(data []byte) (hookPayload, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return hookPayload{}, errors.New(HookEmptyPayloadErr)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return hookPayload{}, err
	}
	if raw == nil {
		return hookPayload{}, errors.New(HookEmptyPayloadErr)
	}
	p := hookPayload{raw: raw}
	if call, ok := rawObject(raw, "toolCall"); ok {
		p.call = call
	}
	p.Workspace = hookWorkspace(raw)
	if failed, ok := raw["error"]; ok && !isBlankJSON(failed) {
		p.Failed = true
	}
	return p, nil
}

func hookWorkspace(raw map[string]json.RawMessage) string {
	if cwd := rawString(raw, "cwd"); cwd != "" {
		return cwd
	}
	var paths []string
	if value, ok := raw["workspacePaths"]; ok && json.Unmarshal(value, &paths) == nil {
		for _, path := range paths {
			if path != "" {
				return path
			}
		}
	}
	if dir := rawString(raw, "workspace", "projectDir"); dir != "" {
		return dir
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return ""
}

func rawObject(raw map[string]json.RawMessage, key string) (map[string]json.RawMessage, bool) {
	value, ok := raw[key]
	if !ok {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(value, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func rawFirst(raw map[string]json.RawMessage, keys ...string) json.RawMessage {
	for _, key := range keys {
		if value, ok := raw[key]; ok && !isNull(value) {
			return value
		}
	}
	return nil
}

func rawString(raw map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var text string
		if value, ok := raw[key]; ok && json.Unmarshal(value, &text) == nil && text != "" {
			return text
		}
	}
	return ""
}

func isNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isBlankJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return isNull(trimmed) || bytes.Equal(trimmed, []byte(`""`)) || bytes.Equal(trimmed, []byte("false")) || bytes.Equal(trimmed, []byte("0"))
}

func (p hookPayload) toolCall() (string, map[string]any, bool) {
	name := ""
	if p.call != nil {
		name = rawString(p.call, hookCallNameKeys...)
	}
	if name == "" {
		name = rawString(p.raw, hookNameKeys...)
	}
	if name == "" {
		return "", nil, false
	}
	var args json.RawMessage
	if p.call != nil {
		args = rawFirst(p.call, hookCallArgsKeys...)
	}
	if args == nil {
		args = rawFirst(p.raw, hookArgsKeys...)
	}
	return name, hookInput(args), true
}

func hookInput(raw json.RawMessage) map[string]any {
	text := ""
	if json.Unmarshal(raw, &text) == nil && strings.HasPrefix(strings.TrimSpace(text), "{") {
		raw = json.RawMessage(text)
	}
	var input map[string]any
	if err := json.Unmarshal(raw, &input); err != nil || input == nil {
		return map[string]any{}
	}
	return input
}

func withToolPath(input map[string]any) map[string]any {
	for _, key := range hookPathKeys {
		if path, ok := input[key].(string); ok && path != "" {
			input["path"] = path
			break
		}
	}
	return input
}

func ownTool(name string) (string, bool) {
	if slices.Contains(exposedToolNames, name) {
		return name, true
	}
	if !strings.HasPrefix(name, "mcp") && !strings.Contains(name, "endmin") {
		return "", false
	}
	for _, tool := range ownToolNames {
		if strings.HasSuffix(name, "_"+tool) {
			return tool, true
		}
	}
	return "", false
}

func CanonicalToolName(name string) string {
	return canonicalToolName(name)
}

func ExposedToolNames() []string {
	return slices.Clone(exposedToolNames)
}

func canonicalToolName(name string) string {
	if tool, ok := ownTool(name); ok {
		return tool
	}
	if tool, ok := hookToolNames[name]; ok {
		return tool
	}
	return name
}

func writeHookDecision(w io.Writer, decision, reason string) error {
	return writeHookJSON(w, hookDecision{Decision: decision, Reason: reason})
}

func writeHookContext(w io.Writer, text string) error {
	return writeHookJSON(w, hookContext{InjectSteps: []hookStep{{SystemMessage: hookSystemMessage{SystemMessage: text}}}})
}

func writeHookJSON(w io.Writer, value any) error {
	if w == nil {
		return errors.New("no stdout")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}
