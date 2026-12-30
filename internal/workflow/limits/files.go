package limits

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/vfs"
)

// RunFile is why an agent's own file tool may not touch a file of the run
// store; empty when it may.
func RunFile(store workflow.Store, cwd string, marker spec.Marker, ev adapter.ToolCallEvent) string {
	switch ev.ToolName {
	case "read", "ls", "grep", "find", "edit", "write":
	default:
		return ""
	}
	paths := toolloop.InputEditPaths(ev.Input)
	if path, ok := ev.Input["path"].(string); ok {
		paths = append(paths, path)
	}
	for _, path := range paths {
		if reason := vfs.NativeProblem(store, cwd, marker, ev.ToolName, path); reason != "" {
			return reason
		}
	}
	return ""
}
