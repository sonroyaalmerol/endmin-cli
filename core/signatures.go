package core

import (
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// toolSignaturesPrompt gives the tool arguments to agents, such as agy, that
// show a model only the names of the tools it reaches through call_mcp_tool
// and make it read a schema file to learn the arguments: one file read, and
// one turn, per tool otherwise.
var toolSignaturesPrompt = prompt.New("core/toolSignatures", "## Tool arguments\n\nThe arguments of the endmin tools you call through {{tool \"call_mcp_tool\"}}, so you need not read their schema files (? marks an optional one):\n{{.Signatures}}", "Signatures")

// maxEnumShown is how many choices of an argument are spelled out.
const maxEnumShown = 8

func toolSignatures(tools []mcp.Tool) prompt.Text {
	lines := make([]string, 0, len(tools))
	for _, tool := range tools {
		// A tool agy loads as a function shows the model its own schema.
		if tool.Meta.AlwaysLoad {
			continue
		}
		lines = append(lines, "- "+tool.Name+"("+signatureArgs(tool.InputSchema)+")")
	}
	if len(lines) == 0 {
		return prompt.Text{}
	}
	return toolSignaturesPrompt.With(map[string]any{"Signatures": strings.Join(lines, "\n")})
}

func signatureArgs(schema json.RawMessage) string {
	var parsed struct {
		Properties map[string]struct {
			Type any      `json:"type"`
			Enum []string `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if json.Unmarshal(schema, &parsed) != nil || len(parsed.Properties) == 0 {
		return ""
	}
	names := make([]string, 0, len(parsed.Properties))
	for name := range parsed.Properties {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		ra, rb := slices.Contains(parsed.Required, a), slices.Contains(parsed.Required, b)
		if ra != rb {
			if ra {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	args := make([]string, 0, len(names))
	for _, name := range names {
		prop := parsed.Properties[name]
		arg := name
		if !slices.Contains(parsed.Required, name) {
			arg += "?"
		}
		switch {
		case len(prop.Enum) > 0 && len(prop.Enum) <= maxEnumShown:
			arg += ": " + strings.Join(prop.Enum, "|")
		case prop.Type != nil:
			if kind, ok := prop.Type.(string); ok && kind != "string" {
				arg += ": " + kind
			}
		}
		args = append(args, arg)
	}
	return strings.Join(args, ", ")
}

// agyOverrides answer the sections of agy's own system prompt that work
// against a workflow stage. agy's text cannot be removed, but ours follows it.
var agyOverrides = prompt.New("core/agyOverrides", "## Overrides\n\nThese rules replace the parts of the Antigravity instructions that conflict with them; the Endmin instructions above stand:\n"+
	"- Do not end your turn to ask for clarification or to wait for the operator. Ask only with {{tool \"ask_user\"}}, which returns the answer in the same turn. When nobody can answer, take the safest reading, record it in the handoff, and continue.\n"+
	"- Do not write artifacts, reports or scratch files to the app data directory: what a stage found goes into {{tool \"workflow_handoff\"}}, and the stage ends only when that call succeeds.\n"+
	"- When a call answers with a job id, call {{tool \"worker_wait\"}} with it before you end the turn; ending the turn does not wait for it.\n"+
	"- Add docstrings and comments only where the rules for code above allow them.\n")

// agyNotesFor is what a new session of the model in use needs appended to its
// system prompt: only agy has a prompt of its own to answer and hides tool
// arguments from the model.
func (h *Host) agyNotesFor(hr *hostRuntime, model string) prompt.Text {
	if !isAgyRuntime(hr, model) {
		return prompt.Text{}
	}
	return prompt.Join(agyOverrides.Text(), toolSignatures(h.bridge.tools.Tools()))
}

// isAgyRuntime reports whether a session on model served by hr runs on agy. The
// model itself only names it while the session is still addressed by its key:
// the runtime that answers it knows, by its profile or by its provider.
func isAgyRuntime(hr *hostRuntime, model string) bool {
	if hr != nil && (hr.profileOf() != nil || runtimeProvider(hr) == spec.DriverProvider) {
		return true
	}
	return spec.IsAntigravity(model)
}
