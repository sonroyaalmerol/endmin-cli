package codegraph

import "github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"

func init() {
	for _, spec := range append(Specs(), SemanticSpecs()...) {
		adapter.Register(spec)
	}
}
