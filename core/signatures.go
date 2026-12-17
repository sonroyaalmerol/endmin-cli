package core

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// toolSignaturesHead opens the list of tool arguments given to agents, such as
// agy, that show a model only tool names and make it read a schema file to
// learn the arguments: one file read, and one turn, per tool otherwise.
const toolSignaturesHead = "\n\n## Tool arguments\n\nThe arguments of the endmin tools, so you need not read their schema files (? marks an optional one):\n"

// maxEnumShown is how many choices of an argument are spelled out.
const maxEnumShown = 8

func toolSignatures(tools []coding.MCPTool) string {
	if len(tools) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(toolSignaturesHead)
	for _, tool := range tools {
		b.WriteString("- ")
		b.WriteString(tool.Name)
		b.WriteByte('(')
		b.WriteString(signatureArgs(tool.InputSchema))
		b.WriteString(")\n")
	}
	return b.String()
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
func (h *Host) signaturesFor() string {
	if !spec.IsAntigravity(h.sess.desiredModel()) {
		return ""
	}
	return toolSignatures(h.bridge.tools.Tools())
}
