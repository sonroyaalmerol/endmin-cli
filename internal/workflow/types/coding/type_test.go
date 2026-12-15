package coding_test

import (
	"io/fs"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/execute"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/plan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/research"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestContractsServeTheStagePackagesAndWorkerBriefs(t *testing.T) {
	tree := coding.Type().Contracts
	want := map[string]string{
		"stages/01_research/CONTEXT.md": research.Contract,
		"stages/02_design/CONTEXT.md":   design.Contract,
		"stages/03_plan/CONTEXT.md":     plan.Contract,
		"stages/04_execute/CONTEXT.md":  execute.Contract,
	}
	for name, contract := range want {
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			t.Fatalf("ReadFile(%q) err = %v", name, err)
		}
		if string(data) != contract {
			t.Fatalf("%s is not the stage package's contract", name)
		}
	}
	for _, brief := range []string{"workers/discover.md", "workers/review.md"} {
		if _, err := fs.Stat(tree, brief); err != nil {
			t.Fatalf("Stat(%q) err = %v", brief, err)
		}
	}
}
