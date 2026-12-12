package workflow

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestModelConfigStageNamesMatchWorkflow(t *testing.T) {
	want := []string{
		modelconfig.StageResearch,
		modelconfig.StageDesign,
		modelconfig.StagePlan,
		modelconfig.StageExecute,
	}
	if !slices.Equal(endminworkflow.StageNames, want) {
		t.Fatalf("modelconfig stages = %v, workflow stages = %v", want, endminworkflow.StageNames)
	}
	for _, stage := range want {
		if !modelconfig.ValidStage(stage) {
			t.Fatalf("ValidStage(%q) = false", stage)
		}
	}
	if modelconfig.ValidStage("discover") {
		t.Fatalf("ValidStage(discover) = true")
	}
}
