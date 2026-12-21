package ops

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools of the ops workflow, for its prompts to name.
func init() {
	prompt.Tools(WorkerName, TaskName, historyName)
}
