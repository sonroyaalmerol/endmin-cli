package core

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// toolSignaturesHead opens the list of tool arguments given to agents, such as
// agy, that show a model only the names of the tools it reaches through
// call_mcp_tool and make it read a schema file to learn the arguments: one
// file read, and one turn, per tool otherwise.
const toolSignaturesHead = "\n\n## Tool arguments\n\nThe arguments of the endmin tools you call through call_mcp_tool, so you need not read their schema files (? marks an optional one):\n"

// maxEnumShown is how many choices of an argument are spelled out.
const maxEnumShown = 8

func toolSignatures(tools []coding.MCPTool) string {
	lines := make([]string, 0, len(tools))
	for _, tool := range tools {
		// A tool agy loads as a function shows the model its own schema.
		if tool.Meta.AlwaysLoad {
			continue
		}
		lines = append(lines, "- "+tool.Name+"("+signatureArgs(tool.InputSchema)+")")
	}
	if len(lines) == 0 {
		return ""
	}
	return toolSignaturesHead + strings.Join(lines, "\n") + "\n"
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

// signaturesFor is the tool argument list a new session of the model in use
// needs: only agy hides the arguments from the model.
func (h *Host) signaturesFor(hr *hostRuntime, model string) string {
	if !isAgyRuntime(hr, model) {
		return ""
	}
	return toolSignatures(h.bridge.tools.Tools())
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
