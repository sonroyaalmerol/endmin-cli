package coding

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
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
	for _, tool := range scoutTools(t.TempDir(), map[string]bool{}, nil, scoutInputs{}) {
		scout = append(scout, tool.Name)
	}
	scout = append(scout, scoutBuiltins...)
	readers := map[*prompt.Source][]string{
		ImplementerSystemPrompt:     implementer,
		implement.ScriptGuidance:    implementer,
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

func TestEveryStageNamesOnlyToolsTheHostServes(t *testing.T) {
	workspace, err := toolloop.WorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	served := slices.Concat(toolNames(Describe(spec.ModelConfig{})), EveryStage)
	for _, tool := range slices.Concat(workspace, toolloop.NewWebClient().Tools()) {
		served = append(served, tool.Name)
	}
	for number, stage := range workflow.Stages {
		for _, name := range stage.Contract.Tools() {
			if !slices.Contains(served, name) {
				t.Errorf("stage %d names %s, which the host does not serve", number, name)
			}
		}
	}
}

func toolNames(desc adapter.Description) []string {
	names := make([]string, 0, len(desc.Tools))
	for _, tool := range desc.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestScriptGuidanceReachesCodingRolesWithScripts(t *testing.T) {
	guide := implement.ScriptGuidance.Text().String()
	for _, src := range []*prompt.Source{routingPrompt, ImplementerSystemPrompt, ScoutSystemPrompt, ReviewerSystemPrompt} {
		want := src == routingPrompt || src == ImplementerSystemPrompt
		if got := strings.Count(src.Text().String(), guide); (want && got != 1) || (!want && got != 0) {
			t.Errorf("%s includes script guidance %d times", src.Name(), got)
		}
	}
	for stage := range workflow.Stages {
		for _, name := range implement.ScriptGuidance.Tools() {
			if !slices.Contains(StageTools(stage), name) {
				t.Errorf("stage %d lacks %s named in script guidance", stage, name)
			}
		}
	}
}
