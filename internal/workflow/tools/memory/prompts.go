package memory

import "github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(ReadName, WriteName)
}
