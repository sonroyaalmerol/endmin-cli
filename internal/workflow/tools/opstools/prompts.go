package opstools

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(HTTPCheckName, KubectlName, NetCheckName)
}
