package llm

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

// ErrPlaceholderInShell says a command held a placeholder no one fills in.
var ErrPlaceholderInShell = errors.New("a {{secret:NAME}} placeholder stands for a value you cannot see, and bash does not fill it in; have the command read the value from its file or environment variable instead")

// Gated wraps a workspace tool so that its result and errors pass gate on
// their way to the model, and what it writes to a file is restored first. root
// resolves the tool's relative paths.
func Gated(gate *modelio.Gate, root string, tool Tool) Tool {
	if gate == nil {
		return tool
	}
	run := tool.Run
	tool.Run = func(ctx context.Context, args json.RawMessage) (string, error) {
		source := CallSource(tool.Name, args)
		args, err := RestoreArgs(gate, root, tool.Name, args)
		if err != nil {
			return "", err
		}
		text, err := run(ctx, args)
		return gate.ToModel(ctx, modelio.Input{Source: source, Text: text}), gate.Err(ctx, source, err)
	}
	// Every way of running the tool passes the gate. Images cannot be
	// screened; their text can.
	if runImages := tool.RunImages; runImages != nil {
		tool.RunImages = func(ctx context.Context, args json.RawMessage) (string, []Image, error) {
			source := CallSource(tool.Name, args)
			args, err := RestoreArgs(gate, root, tool.Name, args)
			if err != nil {
				return "", nil, err
			}
			text, images, err := runImages(ctx, args)
			return gate.ToModel(ctx, modelio.Input{Source: source, Text: text}), images, gate.Err(ctx, source, err)
		}
	}
	return tool
}

// RestoreArgs undoes, in the arguments of a tool that writes a file, what the
// gate changed in the text the model worked from.
func RestoreArgs(gate *modelio.Gate, root, name string, args json.RawMessage) (json.RawMessage, error) {
	if gate == nil {
		return args, nil
	}
	// The placeholder has no character JSON escapes, so its absence shows in
	// the raw arguments.
	if !strings.Contains(bytesView(args), "{{secret:") {
		return args, nil
	}
	if name == BashToolName {
		if _, err := gate.FromModel(bytesView(args), ""); err != nil {
			return nil, ErrPlaceholderInShell
		}
		return args, nil
	}
	var fields []string
	switch name {
	case WriteToolName:
		fields = []string{"content"}
	case EditToolName, EditFileToolName, GoBreakCheckToolName:
		fields = []string{"old", "new"}
	default:
		return args, nil
	}
	var values map[string]any
	if err := json.Unmarshal(args, &values); err != nil {
		return args, nil // the tool reports malformed arguments itself
	}
	path, _ := values["path"].(string)
	if path != "" && !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	current := ""
	if data, err := os.ReadFile(path); err == nil {
		current = bytesView(data)
	}
	for _, field := range fields {
		text, ok := values[field].(string)
		if !ok {
			continue
		}
		restored, err := gate.FromModel(text, current)
		if err != nil {
			return nil, err
		}
		values[field] = restored
	}
	return json.Marshal(values)
}

// bytesView is data as a string, without copying; data must not change while
// it is in use.
func bytesView(data []byte) string {
	return unsafe.String(unsafe.SliceData(data), len(data))
}

// CallSource names a tool call for the user: "read_file config/.env".
func CallSource(name string, args json.RawMessage) string {
	var about struct {
		Path    string `json:"path"`
		Command string `json:"command"`
		URL     string `json:"url"`
		Query   string `json:"query"`
		Pattern string `json:"pattern"`
		Target  string `json:"target"`
	}
	if err := base.Unmarshal(args, &about); err != nil {
		return name
	}
	for _, detail := range []string{about.Path, about.Command, about.URL, about.Pattern, about.Query} {
		if detail = strings.Join(strings.Fields(detail), " "); detail != "" {
			if runes := []rune(detail); len(runes) > 80 {
				detail = string(runes[:80]) + "…"
			}
			if about.Target != "" {
				detail += " on " + about.Target
			}
			return name + " " + detail
		}
	}
	return name
}

// gateMessages is the last check before a request leaves for a model: it
// covers what any caller may have forgotten. Messages are copied only when one
// of them changes.
func gateMessages(ctx context.Context, gate *modelio.Gate, model string, messages []Message) []Message {
	if gate == nil || len(messages) == 0 {
		return messages
	}
	out := messages
	change := func(i int) *Message {
		if &out[0] == &messages[0] {
			out = append([]Message(nil), messages...)
		}
		return &out[i]
	}
	source := "a message to " + model
	for i := range messages {
		if clean := gate.ToModel(ctx, modelio.Input{Source: source, Text: messages[i].Content}); clean != messages[i].Content {
			change(i).Content = clean
		}
		for j, call := range messages[i].ToolCalls {
			if clean := gate.ToModel(ctx, modelio.Input{Source: source, Text: call.Arguments}); clean != call.Arguments {
				m := change(i)
				m.ToolCalls = append([]ToolCall(nil), m.ToolCalls...)
				m.ToolCalls[j].Arguments = clean
			}
		}
	}
	return out
}
