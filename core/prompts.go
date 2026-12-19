package core

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// The host's own tools and facts, for prompts to name them.
func init() {
	prompt.Tools(WaitToolName, TodoToolName)
	prompt.Tools(WorkspaceToolNames...)
	prompt.Tools(PassthroughToolNames...)
	prompt.Func("memoryCategories", categoryList)
}

var bridgeGuidance = prompt.New("core/bridgeGuidance", `Batch independent reads. For a pending job, call {{tool "worker_wait"}} with its ID until it finishes. Ask via {{tool "ask_user"}}. If nobody can answer, proceed on the safest assumption and record it.`)
