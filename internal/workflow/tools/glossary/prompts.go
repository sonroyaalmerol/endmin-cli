package glossary

import "github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"

func init() {
	adapter.Register(Spec())
}
