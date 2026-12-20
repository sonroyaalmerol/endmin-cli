package toolloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

// Inputs run before the interpreter starts. Only workspace-local reads
// are available. Results cross the process boundary as data, never Go source.
type scriptInput struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

func (w workspace) scriptInputs(ctx context.Context, inputs []scriptInput) ([]string, error) {
	if len(inputs) > 16 {
		return nil, errors.New("run_script accepts up to 16 inputs")
	}
	w.allow = nil
	w.mount = nil
	var out []string
	remaining := 2 << 20
	for i, input := range inputs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if w.builtins != nil && !slices.Contains(w.builtins, input.Tool) {
			return nil, fmt.Errorf("input %d: %q is unavailable here", i+1, input.Tool)
		}
		var tool Tool
		switch input.Tool {
		case GitInspectToolName:
			tool = gitInspectTool(w)
		case GlobFilesToolName:
			tool = globFilesTool(w)
		case GrepSearchToolName:
			tool = grepSearchTool(w)
		default:
			return nil, fmt.Errorf("input %d: use git_inspect, glob_files or grep_search", i+1)
		}
		if len(input.Args) == 0 || input.Args[0] != '{' {
			return nil, fmt.Errorf("input %d: args must be an object", i+1)
		}
		text, err := tool.Run(ctx, input.Args)
		if err != nil {
			return nil, fmt.Errorf("input %d (%s): %w", i+1, input.Tool, err)
		}
		if !utf8.ValidString(text) {
			return nil, fmt.Errorf("input %d is not UTF-8 text", i+1)
		}
		remaining -= len(text)
		if remaining < 0 {
			return nil, errors.New("run_script inputs exceed 2 MiB in total. Narrow the paths or filter the search")
		}
		out = append(out, text)
	}
	return out, nil
}
