package coding_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestEveryStageToolIsKnown pins that each tool a stage activates is in the
// host's known set. Activation silently drops a name the host does not know,
// so a stage prompt that names it would send the model to a tool it cannot
// call.
func TestEveryStageToolIsKnown(t *testing.T) {
	known, _ := coding.ToolSets(newEnv(t).engine.Describe())
	for stage := 0; stage <= 3; stage++ {
		for _, name := range coding.StageTools(stage) {
			if !slices.Contains(known, name) {
				t.Errorf("stage %d activates %q, which the host does not know, so it is dropped", stage, name)
			}
		}
	}
}
