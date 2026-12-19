package inprocess

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

func TestToolKind(t *testing.T) {
	cases := map[string]string{
		"read":             acp.ToolKindRead,
		"read_file":        acp.ToolKindRead,
		"workflow_read":    acp.ToolKindRead,
		"ls":               acp.ToolKindSearch,
		"glob_files":       acp.ToolKindSearch,
		"grep_search":      acp.ToolKindSearch,
		"codegraph_search": acp.ToolKindSearch,
		"edit":             acp.ToolKindEdit,
		"write":            acp.ToolKindEdit,
		"apply_patch":      acp.ToolKindEdit,
		"bash":             acp.ToolKindExecute,
		"web_fetch":        acp.ToolKindFetch,
		"web_search":       acp.ToolKindSearch,
		"unknown_tool":     acp.ToolKindOther,
		"":                 acp.ToolKindOther,
	}
	for name, want := range cases {
		if got := toolKind(name); got != want {
			t.Fatalf("toolKind(%q) = %q, want %q", name, got, want)
		}
	}
}
