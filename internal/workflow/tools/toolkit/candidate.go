package toolkit

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// ParamSingle is what a model sets to say a task a rule took for a whole
// workflow's work is one step.
const ParamSingle = "single"

const paramSingleDescription = "Set it only after this tool said the task reads like a whole workflow's work, and it is one step after all."

// WholeWorkflow is tool, lent to another workflow's session, refusing once
// each task that fires reads like work for the lender's whole workflow,
// with refusal. The model decides: called again with single set, the task
// goes through. The task is the tool's task parameter.
func WholeWorkflow(tool Tool, fires func(task string) bool, refusal string) Tool {
	var mu sync.Mutex
	refused := map[string]bool{}
	spec := tool.Spec
	spec.Parameters = withSingle(spec.Parameters)
	return Tool{
		Spec: spec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(params, &fields); err != nil {
				return tool.Run(ctx, params, update)
			}
			var single bool
			if raw, ok := fields[ParamSingle]; ok {
				if err := json.Unmarshal(raw, &single); err != nil {
					return Fail("%s must be true or false", ParamSingle), nil
				}
				delete(fields, ParamSingle)
				stripped, err := json.Marshal(fields)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				params = stripped
			}
			var task string
			if err := json.Unmarshal(fields["task"], &task); err == nil && !single && fires(task) {
				key := strings.Join(strings.Fields(task), " ")
				mu.Lock()
				first := !refused[key]
				refused[key] = true
				mu.Unlock()
				if first {
					return Fail("%s", refusal), nil
				}
			}
			return tool.Run(ctx, params, update)
		},
	}
}

func withSingle(schema json.RawMessage) json.RawMessage {
	var parsed map[string]any
	if err := json.Unmarshal(schema, &parsed); err != nil {
		return schema
	}
	props, ok := parsed["properties"].(map[string]any)
	if !ok {
		return schema
	}
	props[ParamSingle] = map[string]any{"type": "boolean", "description": paramSingleDescription}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return schema
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes()))
}
