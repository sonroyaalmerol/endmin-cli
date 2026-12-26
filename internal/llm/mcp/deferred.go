package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	LoadToolName = "load_tool"
	RunToolName  = "run_tool"

	loadToolSchema = `{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string"}}}`
	runToolSchema  = `{"type":"object","additionalProperties":false,"required":["name","arguments"],"properties":{"name":{"type":"string"},"arguments":{"type":"object"}}}`
)

var (
	loadToolPrompt = prompt.New("mcp/loadTool", `Read what a tool does, its arguments schema and its guidance before you first call it with {{tool "run_tool"}}. The tools: {{.Names}}.`, "Names")
	runToolPrompt  = prompt.New("mcp/runTool", `Call a tool that {{tool "load_tool"}} described, with its name and arguments.`)
)

func init() {
	prompt.Tools(LoadToolName, RunToolName)
}

type DeferredTool struct {
	Tool
	Prompt prompt.Text
}

type DeferredSet struct {
	tools map[string]deferredEntry
}

type deferredEntry struct {
	DeferredTool
	schema    contract.Schema
	schemaErr error
}

type toolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func NewDeferredSet(tools []DeferredTool) (DeferredSet, error) {
	set := DeferredSet{tools: make(map[string]deferredEntry, len(tools))}
	var problems []error
	for _, tool := range tools {
		schema, err := contract.Parse(tool.InputSchema)
		if err != nil {
			err = fmt.Errorf("%s: %w", tool.Name, err)
			problems = append(problems, err)
		}
		set.tools[tool.Name] = deferredEntry{DeferredTool: tool, schema: schema, schemaErr: err}
	}
	return set, errors.Join(problems...)
}

func (s DeferredSet) Has(name string) bool {
	_, ok := s.tools[name]
	return ok
}

func (s DeferredSet) Tools() []Tool {
	if len(s.tools) == 0 {
		return nil
	}
	return []Tool{
		{Name: LoadToolName, Description: s.Description(LoadToolName).String(), InputSchema: json.RawMessage(loadToolSchema)},
		{Name: RunToolName, Description: s.Description(RunToolName).String(), InputSchema: json.RawMessage(runToolSchema)},
	}
}

func (s DeferredSet) Description(name string) prompt.Text {
	switch name {
	case LoadToolName:
		return loadToolPrompt.With(map[string]any{"Names": strings.Join(slices.Sorted(maps.Keys(s.tools)), ", ")})
	case RunToolName:
		return runToolPrompt.Text()
	}
	return prompt.Text{}
}

func (s DeferredSet) Load(args json.RawMessage) (name string, result Result) {
	var call toolCall
	if err := json.Unmarshal(args, &call); err != nil {
		return "", invalidArguments(err)
	}
	entry, ok := s.tools[call.Name]
	if !ok {
		return call.Name, notDeferred(call.Name)
	}
	parts := []string{entry.Description, "## Arguments schema\n" + string(entry.InputSchema), entry.Prompt.String()}
	return call.Name, Result{Text: strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), "\n\n")}
}

func (s DeferredSet) Unwrap(args json.RawMessage) (name string, inner json.RawMessage, refusal *Result) {
	var call toolCall
	if err := json.Unmarshal(args, &call); err != nil {
		result := invalidArguments(err)
		return "", nil, &result
	}
	entry, ok := s.tools[call.Name]
	if !ok {
		result := notDeferred(call.Name)
		return "", nil, &result
	}
	if entry.schemaErr != nil {
		return "", nil, &Result{IsError: true, Text: entry.schemaErr.Error()}
	}
	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage(`{}`)
	}
	inner = edit.Fit(call.Arguments, entry.InputSchema)
	if err := entry.schema.Validate(inner); err != nil {
		return "", nil, &Result{IsError: true, Text: fmt.Sprintf("%s: %v", call.Name, err)}
	}
	return call.Name, inner, nil
}

func Unwrapped(name string, args json.RawMessage) (string, json.RawMessage) {
	if name != RunToolName {
		return name, args
	}
	var call toolCall
	if err := json.Unmarshal(args, &call); err != nil || call.Name == "" {
		return name, args
	}
	return call.Name, call.Arguments
}

func invalidArguments(err error) Result {
	return Result{IsError: true, Text: "invalid arguments: " + err.Error()}
}

func notDeferred(name string) Result {
	return Result{IsError: true, Text: fmt.Sprintf("no tool named %q can be loaded or run here: the names are in the %s description", name, LoadToolName)}
}
