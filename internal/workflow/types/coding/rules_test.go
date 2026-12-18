package coding_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// TestARuleBrokenByTheImplementerComesBack covers the whole way: the edit says
// so, the first report is sent back, and what stays reaches the orchestrator.
func TestARuleBrokenByTheImplementerComesBack(t *testing.T) {
	testkit.RequireGit(t)
	e := workerNewEnv(t)
	e.repo = workerInitRepo(t)
	e.fake.SetCwd(e.repo)
	prepareImplementRun(e, "run-rules1")
	e.runner.Handler = func(call Call) (adapter.Result, error) {
		if call.Name != "git" {
			return e.exec(call)
		}
		return execrun.Runner{}.Run(t.Context(), call.Name, call.Args, call.Opts, nil)
	}
	e.useModels(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"zai/glm-5.4"}}})
	var results []string
	e.llmScript = func(index int, request map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", "write", `{"path":"retry_rules.go","content":"package a\n\n// TODO: retry\nvar tries = 1\n"}`)
		}
		messages, _ := request["messages"].([]any)
		last, _ := messages[len(messages)-1].(map[string]any)
		content, _ := last["content"].(string)
		results = append(results, content)
		return testkit.LLMSubmit("## Changes\nWrote retry_rules.go.\n\n## Checks\nnone\n", "done")
	}
	done, err := e.impl.Execute(t.Context(), coding.ImplementParams{Prompt: "Only step 1", RunID: "run-rules1"}, nil)
	workerMust(t, err)
	const finding = "retry_rules.go:3 placeholder"
	if len(results) != 2 || !strings.Contains(results[0], finding) || !strings.Contains(results[1], finding) {
		t.Fatalf("the worker read %q, want the finding after its edit and after its first report", results)
	}
	if done.IsError || !strings.Contains(done.Text, finding) {
		t.Fatalf("done = %+v, want the finding for the orchestrator", done)
	}
}

func TestImplementersAndThePrimaryKnowTheRules(t *testing.T) {
	const rule = "Comments say why, not what"
	if prompt := coding.ImplementerPrompt("task", "plan", "step"); !strings.Contains(prompt, rule) {
		t.Fatal("the implementer is not told the rules")
	}
	if !strings.Contains(coding.Type().Prompt.String(), rule) {
		t.Fatal("the primary model is not told the rules")
	}
}
