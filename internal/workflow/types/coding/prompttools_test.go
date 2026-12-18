package coding

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
)

// TestEveryPromptNamesOnlyToolsItsReaderHas: a tool another session has is
// still one this reader cannot call.
func TestEveryPromptNamesOnlyToolsItsReaderHas(t *testing.T) {
	var implementer []string
	implementer = append(implementer, ImplementerBuiltins...)
	for _, tool := range implementerTools(t.TempDir(), nil, nil) {
		implementer = append(implementer, tool.Name)
	}
	implementer = append(implementer, design.Name)
	var scout []string
	for _, tool := range scoutTools(t.TempDir(), map[string]bool{}, nil) {
		scout = append(scout, tool.Name)
	}
	readers := map[*prompt.Source][]string{
		ImplementerSystemPrompt:     implementer,
		ScoutSystemPrompt:           scout,
		ReviewerSystemPrompt:        scout,
		workerBriefs["discover.md"]: scout,
		workerBriefs["review.md"]:   scout,
	}
	for number, stage := range workflow.Stages {
		readers[stage.Contract] = StageTools(number)
	}
	for source, offered := range readers {
		if source == nil {
			t.Fatal("a reader's prompt is missing")
		}
		for _, name := range source.Tools() {
			if !slices.Contains(offered, name) {
				t.Errorf("%s names %s, which its reader is not offered", source.Name(), name)
			}
		}
	}
}
