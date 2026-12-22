package codegraph

import "github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

func init() {
	prompt.Tools(Names()...)
}
