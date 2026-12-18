package gitops

import "github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(CheckoutName, GitName, EvaluateName, PublishName, SyncName)
	for _, tool := range fileTools {
		prompt.Tools(tool.to)
	}
}
