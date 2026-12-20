package toolloop

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
)

// Inputs run before the interpreter starts. Only workspace-local reads
// are available. Results cross the process boundary as data, never Go source.
type scriptInput struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

func (w workspace) scriptInputs(ctx context.Context, inputs []scriptInput) ([]string, error) {
	if len(inputs) > maxScriptInputs {
		return nil, fmt.Errorf("%s accepts up to %d inputs", RunScriptToolName, maxScriptInputs)
	}
	w.allow = nil
	w.mount = nil
	var out []string
	remaining := maxScriptMiB << 20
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
			return nil, fmt.Errorf("input %d: use %s", i+1, strings.Join(scriptInputTools, ", "))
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
			return nil, fmt.Errorf("%s inputs exceed %d MiB in total. Narrow the paths or filter the search", RunScriptToolName, maxScriptMiB)
		}
		out = append(out, text)
	}
	return out, nil
}

var scriptInputTools = []string{GitInspectToolName, GlobFilesToolName, GrepSearchToolName}

const (
	maxScriptInputs = 16
	maxScriptMiB    = 2
)

var scriptDescription = "Prefer Yaegi for custom processing over inline Python. Go statements auto-import " + strings.Join(gorun.SnippetPackages(), ", ") + ". Full package main programs use explicit imports. No os/exec. Read-only by default. Writes require write=true in Execute."

func (w workspace) scriptInputNames() []string {
	var names []string
	for _, name := range scriptInputTools {
		if w.builtins == nil || slices.Contains(w.builtins, name) {
			names = append(names, name)
		}
	}
	return names
}

func (w workspace) scriptSpec() llm.ToolSpec {
	desc := scriptDescription
	inputs := ""
	if names := w.scriptInputNames(); len(names) > 0 {
		desc += fmt.Sprintf(" Code Mode passes up to %d read results (%d MiB total) as os.Args[1:] in input order. Use inputs or args. Reads share the script timeout.", maxScriptInputs, maxScriptMiB)
		if slices.Contains(names, GitInspectToolName) {
			desc += ` Example: {"code":"b, err := os.ReadFile(\"a.go\"); if err != nil { panic(err) }; fmt.Println(string(b) == os.Args[1])","inputs":[{"tool":"` + GitInspectToolName + `","args":{"action":"file","paths":["a.go"]}}]}`
		}
		inputs = fmt.Sprintf(`"inputs":{"type":"array","maxItems":%d,"items":{"type":"object","additionalProperties":false,"required":["tool","args"],"properties":{"tool":{"type":"string","enum":["%s"]},"args":{"type":"object","description":"Use the chosen tool's normal arguments."}}}},`, maxScriptInputs, strings.Join(names, `","`))
	}
	return llm.ToolSpec{
		Name:        RunScriptToolName,
		Description: desc,
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["code"],"properties":{` + inputs + `"code":{"type":"string"},"args":{"type":"array","items":{"type":"string"},"description":"Literal os.Args[1:]"},"stdin":{"type":"string","description":"Text for os.Stdin"},"write":{"type":"boolean","default":false},"timeoutMs":{"type":"integer","minimum":1}}}`),
	}
}
