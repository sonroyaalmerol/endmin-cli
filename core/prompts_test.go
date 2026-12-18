package core

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// TestEveryPromptStatesOnlyWhatTheCodeDecides: core links every workflow
// type, so here every prompt meets every fact the code registers.
func TestEveryPromptStatesOnlyWhatTheCodeDecides(t *testing.T) {
	sources := prompt.Sources()
	if len(sources) == 0 {
		t.Fatal("no prompt is registered")
	}
	for _, source := range sources {
		if _, err := source.Render(); err != nil {
			t.Error(err)
		}
		for _, problem := range source.Check() {
			t.Error(problem)
		}
	}
}

// TestEveryOfferedToolIsKnownToPrompts: a tool a session can be offered is
// one prompts can name, so renaming or adding one reaches them.
func TestEveryOfferedToolIsKnownToPrompts(t *testing.T) {
	for _, typ := range builtinTypes {
		desc := typ.Describe(spec.ModelConfig{})
		known, _ := adapter.DescribedToolSets(desc)
		if typ.ToolSets != nil {
			known, _ = typ.ToolSets(desc)
		}
		for _, name := range known {
			if !prompt.IsTool(name) {
				t.Errorf("the %s workflow offers %q, which no package registers with prompt.Tools", typ.Name, name)
			}
		}
	}
}
