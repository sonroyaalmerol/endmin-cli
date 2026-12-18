package secrets

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// Prompts write a placeholder as {{secret "NAME"}}, in the form the keeper
// fills in.
func init() {
	prompt.Func("secret", Placeholder)
}
