package codegraph

import "github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"

func init() {
	for _, spec := range Specs() {
		adapter.Register(spec)
	}
}
