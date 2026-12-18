package coding_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/execute"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/plan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/research"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestCodingPromptDescribesWorkflowMCPServer(t *testing.T) {
	prompt := coding.Type().Prompt.String()
	for _, want := range []string{"`workflow` MCP server", "call_mcp_tool"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("coding prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "mcp_endmin_workflow_") {
		t.Fatalf("coding prompt names a legacy tool prefix:\n%s", prompt)
	}
}

func TestContractsServeTheStagePackagesAndWorkerBriefs(t *testing.T) {
	tree := coding.Type().Contracts
	want := map[string]string{
		"stages/01_research/CONTEXT.md": research.Contract.Text().String(),
		"stages/02_design/CONTEXT.md":   design.Contract.Text().String(),
		"stages/03_plan/CONTEXT.md":     plan.Contract.Text().String(),
		"stages/04_execute/CONTEXT.md":  execute.Contract.Text().String(),
	}
	for name, contract := range want {
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			t.Fatalf("ReadFile(%q) err = %v", name, err)
		}
		if string(data) != contract {
			t.Fatalf("%s is not the stage package's contract, rendered", name)
		}
	}
	for _, brief := range []string{"workers/discover.md", "workers/review.md"} {
		if _, err := fs.Stat(tree, brief); err != nil {
			t.Fatalf("Stat(%q) err = %v", brief, err)
		}
	}
}
