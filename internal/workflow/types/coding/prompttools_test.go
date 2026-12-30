package coding

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
)

func TestEveryStageNamesOnlyToolsTheHostServes(t *testing.T) {
	workspace, err := toolloop.WorkspaceTools(t.TempDir())
	must.OK(t, err)
	served := slices.Concat(toolNames(Describe(spec.ModelConfig{})), EveryStage)
	for _, tool := range slices.Concat(workspace, toolloop.NewWebClient().Tools()) {
		served = append(served, tool.Name)
	}
	for number, stage := range workflow.Stages {
		if stage.Contract == nil {
			continue
		}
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
	routing := workflow.CodingManifest.System()
	for _, src := range []*prompt.Source{routing, ImplementerSystemPrompt, ScoutSystemPrompt, ReviewerSystemPrompt} {
		want := src == routing || src == ImplementerSystemPrompt
		if got := strings.Count(src.Text().String(), guide); (want && got != 1) || (!want && got != 0) {
			t.Errorf("%s includes script guidance %d times", src.Name(), got)
		}
	}
	for stage := range workflow.Stages {
		if !workflow.ValidStage(stage) {
			continue
		}
		for _, name := range implement.ScriptGuidance.Tools() {
			if !slices.Contains(StageTools(stage), name) {
				t.Errorf("stage %d lacks %s named in script guidance", stage, name)
			}
		}
	}
}
