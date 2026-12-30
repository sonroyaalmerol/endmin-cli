package coding_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestNewUIIsPlannedComponentsFirst(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch("Build a website for a bakery from scratch")
	if kickoff := e.lastMessage().Text; !strings.Contains(kickoff, "component library comes first") || !strings.Contains(kickoff, "Mega Menu") {
		t.Fatalf("the stage was not told:\n%s", kickoff)
	}
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	if fast := e.handoff("Findings\n\n## Plan\nWrite index.html", "fast"); !fast.IsError || !strings.Contains(fast.Text, "not a fast change") {
		t.Fatalf("a fast handoff = %+v", fast)
	}
	e.advanceTo(workflow.StagePlan)
	short := e.handoff("1. Build the hero page", "advance")
	if !short.IsError || !strings.Contains(short.Text, "Tooltip") {
		t.Fatalf("a plan without components = %+v", short)
	}
	if full := e.handoff("1. Build "+strings.Join(frontend.Components, ", "), "advance"); full.IsError {
		t.Fatalf("a plan with every component = %+v", full)
	}
}

func TestOtherWorkIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	if kickoff := e.lastMessage().Text; strings.Contains(kickoff, "Frontend work") {
		t.Fatalf("kickoff:\n%s", kickoff)
	}
}

func TestTheImplementerLooksAtTheUIItChanged(t *testing.T) {
	e := workerNewEnv(t)
	repo := workerInitRepo(t)
	var sentBack string
	e.llmScript = func(index int, request map[string]any) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", "write", `{"path":"App.tsx","content":"export default null\n"}`)
		}
		if messages, ok := request["messages"].([]any); ok && index == 2 {
			if last, ok := messages[len(messages)-1].(map[string]any); ok {
				sentBack, _ = last["content"].(string)
			}
		}
		return testkit.LLMSubmit("## Changes\nWrote App.tsx.\n\n## Checks\nnone\n", "done")
	}
	look := &frontend.Look{}
	cfg := coding.WorkerConfig{Browser: browser.New(browser.Deps{}), Look: look}
	result, err := coding.RunImplementer(t.Context(), e.runner, cfg, e.client(), coding.ImplementInput{Key: "zai/glm-5.4", Prompt: "prompt", Cwd: repo, Feed: quietFeed("zai/glm-5.4")})
	must.OK(t, err)
	if !result.OK || !strings.Contains(sentBack, "have not looked at it") || !strings.Contains(sentBack, "App.tsx") {
		t.Fatalf("sent back %q, result %+v", sentBack, result)
	}
	if look.Check() == nil {
		t.Fatal("the reviewer is not asked to look")
	}
}
