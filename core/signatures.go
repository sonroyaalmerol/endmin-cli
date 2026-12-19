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
var toolSignaturesPrompt = prompt.New("core/toolSignatures", "## Tool arguments\n\nServerName: {{.Server}}. ? marks optional arguments.\n{{.Signatures}}", "Server", "Signatures")

// maxEnumShown is how many choices of an argument are spelled out.
const maxEnumShown = 8

func toolSignatures(server string, tools []mcp.Tool) prompt.Text {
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
	return toolSignaturesPrompt.With(map[string]any{"Server": server, "Signatures": strings.Join(lines, "\n")})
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

// Only AGY needs signatures for tools it loads on demand.
func (h *Host) agyNotesFor(hr *hostRuntime, model string, stage int) prompt.Text {
	if !isAgyRuntime(hr, model) {
		return prompt.Text{}
	}
	return toolSignatures(agyServerName(stage), h.bridge.forStage(stage).Tools())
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
