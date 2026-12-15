// Package secrets keeps secrets out of what the models read.
//
// A Keeper holds the session's secrets: those the user typed, those found in
// text on its way to a model, and the harness's own provider keys. As
// modelio.Middleware it replaces each with a placeholder, {{secret:NAME}},
// and asks the user about strings that only look like one; package scan finds
// those. As a Vault it hands values to the tools that need them.
package secrets

import "context"

// Vault holds secrets the user typed for this session. Values live only in
// host memory: a model sees a secret as its placeholder, {{secret:NAME}}, a
// tool binds the value into the process it starts, and every tool result the
// host returns has the values replaced by their placeholders again.
type Vault interface {
	// Ask prompts the user for the secret name with masked input, saying
	// why it is needed, unless the session already holds it.
	Ask(ctx context.Context, name, purpose string) error
	// Value is the secret's value, for a tool to bind into a process.
	Value(name string) (string, bool)
	// Forget drops a value that turned out to be wrong, so the next Ask
	// prompts again.
	Forget(name string)
	// Redact replaces every held value in text with its placeholder.
	Redact(text string) string
}
