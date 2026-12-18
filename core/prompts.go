package core

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// The host's own tools and facts, for prompts to name them.
func init() {
	prompt.Tools(WaitToolName, TodoToolName)
	prompt.Tools(WorkspaceToolNames...)
	prompt.Tools(PassthroughToolNames...)
	prompt.Func("memoryCategories", categoryList)
	prompt.Func("workspaceTools", func() string { return toolList(WorkspaceToolNames) })
	prompt.Func("eagerTools", func() string {
		return toolList(slices.DeleteFunc(slices.Clone(eagerToolNames), workspaceCallable))
	})
}

// toolList names tools as prose: "`a`, `b` and `c`".
func toolList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = "`" + name + "`"
	}
	if len(quoted) < 2 {
		return strings.Join(quoted, "")
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
}
