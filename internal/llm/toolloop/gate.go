package toolloop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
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
		tool.RunImages = func(ctx context.Context, args json.RawMessage) (string, []llm.Image, error) {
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
	if !strings.Contains(borrow.View(args), "{{secret:") {
		return args, nil
	}
	if name == BashToolName || name == BackgroundToolName {
		if _, err := gate.FromModel(borrow.View(args), ""); err != nil {
			return nil, ErrPlaceholderInShell
		}
		return args, nil
	}
	var fields []string
	switch name {
	case WriteToolName:
		fields = []string{"content"}
	case EditToolName, EditFileToolName, BreakCheckToolName:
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
		current = borrow.View(data)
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
	if before, after := values["old"], values["new"]; name != WriteToolName && before != nil && before == after {
		return nil, errAlreadyThere
	}
	return json.Marshal(values)
}

// errAlreadyThere is for an edit that only swaps a placeholder for the text it
// stands for, which a model takes for a mistake in the file.
var errAlreadyThere = errors.New("nothing to change: a {{secret:name}} placeholder is only how you are shown text that the file holds, so old and new are the same text there. The file is right as it is. Go on with the next step")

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
		if detail = base.OneLine(detail); detail != "" {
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
