package inprocess

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

func toolKind(name string) string {
	lowered := strings.ToLower(strings.TrimSpace(name))
	switch lowered {
	case "read", "read_file", "workflow_read":
		return acp.ToolKindRead
	case "ls", "find", "glob_files", "grep", "grep_search", "workflow_ls", "workflow_grep", "web_search":
		return acp.ToolKindSearch
	case "edit", "write", "apply_patch":
		return acp.ToolKindEdit
	case "run_program":
		return acp.ToolKindExecute
	case "web_fetch":
		return acp.ToolKindFetch
	}
	if strings.Contains(lowered, "search") {
		return acp.ToolKindSearch
	}
	return acp.ToolKindOther
}
