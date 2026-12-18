package frontend

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

// componentGroups is the most plan steps a new component library is built in.
const componentGroups = 8

func init() {
	prompt.Value("ComponentGroups", componentGroups)
}
