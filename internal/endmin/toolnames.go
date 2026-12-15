package endmin

import (
	"slices"
	"strings"
)

var exposedToolNames = []string{ToolWorkflowStart, ToolWorkflowControl, ToolWorkflowHandoff, ToolWorkflowRead, ToolWorkflowLs, ToolWorkflowGrep, ToolWorkflowKnowledgeSearch, ToolWorkflowCheck, ToolWorkflowEvidence, ToolGetSymbols, ToolCodeSymbols, ToolCodeDefinition, ToolCodeCallers, ToolCodeCallees, ToolCodeImpact, ToolDiscoverWorkerName, ToolImplementWorkerName, ToolRefineWorkerName}

var ownToolNames = []string{ToolImplementWorkerName, ToolRefineWorkerName, "workflow_handoff", "workflow_control", "workflow_read", "workflow_ls", "workflow_grep", "workflow_check", "workflow_evidence", "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact", ToolDiscoverWorkerName, "workflow_start"}

var nativeToolNames = map[string]string{
	"read_file":                  "read",
	"view_file":                  "read",
	"read":                       "read",
	"write_file":                 "write",
	"write_to_file":              "write",
	"create_file":                "write",
	"replace":                    "edit",
	"edit_file":                  "edit",
	"replace_file_content":       "edit",
	"multi_replace_file_content": "edit",
	"edit":                       "edit",
	"run_shell_command":          "bash",
	"run_command":                "bash",
	"shell":                      "bash",
}

func ownTool(name string) (string, bool) {
	if slices.Contains(exposedToolNames, name) {
		return name, true
	}
	if !strings.HasPrefix(name, "mcp") && !strings.Contains(name, "endmin") {
		return "", false
	}
	for _, tool := range ownToolNames {
		if strings.HasSuffix(name, "_"+tool) {
			return tool, true
		}
	}
	return "", false
}

func canonicalToolName(name string) string {
	if tool, ok := ownTool(name); ok {
		return tool
	}
	if tool, ok := nativeToolNames[name]; ok {
		return tool
	}
	return name
}

func ExposedToolNames() []string {
	return slices.Clone(exposedToolNames)
}

func CanonicalToolName(name string) string {
	return canonicalToolName(name)
}
