package toolloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
)

// ErrPlaceholderInCode says a script held a placeholder.
var ErrPlaceholderInCode = errors.New("the code holds a {{secret:NAME}} placeholder, and hidden values are not put into code. Pass the placeholder in args and read it from os.Args[1:]")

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
		ctx, args, err := RestoreArgs(ctx, gate, root, tool.Name, args)
		if err != nil {
			return "", err
		}
		text, err := run(ctx, args)
		ScreenScriptDiagnostics(ctx, func(diagnostics string) string {
			return gate.ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: diagnostics})
		})
		return gate.ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: text}), gate.Err(ctx, source, err)
	}
	// Every way of running the tool passes the gate. Images cannot be
	// screened; their text can.
	if runImages := tool.RunImages; runImages != nil {
		tool.RunImages = func(ctx context.Context, args json.RawMessage) (string, []llm.Image, error) {
			source := CallSource(tool.Name, args)
			ctx, args, err := RestoreArgs(ctx, gate, root, tool.Name, args)
			if err != nil {
				return "", nil, err
			}
			text, images, err := runImages(ctx, args)
			return gate.ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: text}), images, gate.Err(ctx, source, err)
		}
	}
	return tool
}

// RestoreArgs undoes, in the arguments of a tool that works on this machine,
// what the gate changed in the text the model worked from. A command gets its
// values from the returned context when it runs. What any other tool sends on,
// such as to a web page, keeps its placeholders.
func RestoreArgs(ctx context.Context, gate *modelio.Gate, root, name string, args json.RawMessage) (context.Context, json.RawMessage, error) {
	if gate == nil || !mayHoldPlaceholder(borrow.View(args)) {
		return ctx, args, nil
	}
	var fields []string
	writes := false
	switch name {
	case BackgroundToolName, RunProgramToolName:
		return withGate(ctx, gate), args, nil
	case WriteToolName:
		fields, writes = []string{"path", "content"}, true
	case EditToolName, EditFileToolName, BreakCheckToolName:
		fields, writes = []string{"path", "old", "new"}, true
	case RunScriptToolName:
		fields = []string{"code", "args", "stdin"}
	case GrepSearchToolName:
		fields = []string{"path", "pattern"}
	case ReadToolName, ReadFileToolName, ListToolName, GlobFilesToolName:
		fields = []string{"path"}
	default:
		return ctx, args, nil
	}
	var values map[string]any
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	if err := decoder.Decode(&values); err != nil {
		return ctx, args, nil // the tool reports malformed arguments itself
	}
	if err := restoreFields(gate, root, values, fields, writes); err != nil {
		return ctx, nil, err
	}
	if edits, ok := values[editsKey].([]any); ok && name == EditFileToolName {
		for i, item := range edits {
			one, ok := item.(map[string]any)
			if !ok {
				continue
			}
			err := restoreFields(gate, root, one, fields, writes)
			if errors.Is(err, errAlreadyThere) {
				err = fmt.Errorf("no file was written, as edits[%d] changes nothing: a {{secret:name}} placeholder is only how you are shown text that the file holds, so its old and new are the same text there. Leave that edit out and send the others again", i)
			}
			if err != nil {
				return ctx, nil, err
			}
		}
	}
	restored, err := json.Marshal(values)
	return ctx, restored, err
}

func restoreFields(gate *modelio.Gate, root string, values map[string]any, fields []string, writes bool) error {
	before, after := values["old"], values["new"]
	file, current := "", ""
	restore := func(field, text string) (string, error) {
		out := modelio.Output{Text: text, File: file, Current: current}
		if literal, _ := values["literal"].(bool); field == "pattern" && !literal {
			out.Fill = quotePattern
		}
		text, err := gate.FromModel(out)
		if err == nil && field == "code" && text != out.Text {
			return "", ErrPlaceholderInCode
		}
		return text, err
	}
	for _, field := range fields {
		var err error
		switch value := values[field].(type) {
		case string:
			values[field], err = restore(field, value)
		case []any:
			for i, item := range value {
				if text, ok := item.(string); ok && err == nil {
					value[i], err = restore(field, text)
				}
			}
		}
		if err != nil {
			return err
		}
		if path, _ := values["path"].(string); field == "path" && writes && path != "" {
			file = path
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
			if data, err := os.ReadFile(path); err == nil {
				current = borrow.View(data)
			}
		}
	}
	if writes && before != nil && before != after && values["old"] == values["new"] {
		return errAlreadyThere
	}
	return nil
}

// errAlreadyThere is for an edit that only swaps a placeholder for the text it
// stands for, which a model takes for a mistake in the file.
var errAlreadyThere = errors.New("nothing to change: a {{secret:name}} placeholder is only how you are shown text that the file holds, so old and new are the same text there. The file is right as it is. Go on with the next step")

// CallSource names a tool call for the user: "read_file config/.env".
func CallSource(name string, args json.RawMessage) string {
	var about struct {
		Path    string   `json:"path"`
		Command string   `json:"command"`
		Argv    []string `json:"argv"`
		URL     string   `json:"url"`
		Query   string   `json:"query"`
		Pattern string   `json:"pattern"`
		Target  string   `json:"target"`
	}
	if err := base.Unmarshal(args, &about); err != nil {
		return name
	}
	if name == EditFileToolName && about.Path == "" {
		about.Path = strings.Join(EditPaths(args), " ")
	}
	for _, detail := range []string{about.Path, about.Command, strings.Join(about.Argv, " "), about.URL, about.Pattern, about.Query} {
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
