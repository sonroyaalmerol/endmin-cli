package coding_test

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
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
	for _, want := range []string{"workflow tools", "workflow_handoff"} {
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
		"stages/01_research/CONTEXT.md": render(t, research.Contract),
		"stages/02_design/CONTEXT.md":   render(t, design.Contract),
		"stages/03_plan/CONTEXT.md":     render(t, plan.Contract),
		"stages/04_execute/CONTEXT.md":  render(t, execute.Contract),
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

func render(t *testing.T, source *prompt.Source) string {
	t.Helper()
	text, err := source.Render()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestPerformanceGuidanceReachesEachCodingRole(t *testing.T) {
	lead := coding.Type().Prompt.String()
	worker := coding.ImplementerPrompt("optimize startup", "", "")
	for role, text := range map[string]string{"lead": lead, "worker": worker} {
		if !strings.Contains(text, "baseline the actual workload before editing") {
			t.Fatalf("%s lacks the baseline instruction", role)
		}
	}
	if !strings.Contains(lead, "permission already granted") || !strings.Contains(lead, "skip a duplicate") {
		t.Fatal("the coding session should reuse authorization and defer mandatory prompts to the tool")
	}
	execution := render(t, execute.Contract)
	for _, want := range []string{"measure", "size", "before/after", "release builds"} {
		if !strings.Contains(execution, want) {
			t.Fatalf("execution instructions missing %q", want)
		}
	}
}
