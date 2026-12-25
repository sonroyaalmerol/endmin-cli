package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

func TestRunLoopJoinsEachToolPromptOnceIntoTheWorkerSystemPrompt(t *testing.T) {
	const guidance = "Use the lookup tool for host status."
	var got string
	agents := func(_ context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
		got = loop.SystemPrompt.String()
		return spec.StageOutput{Stage: spec.StageResearch, Outcome: spec.OutcomeAdvance, Markdown: "ok"}, nil
	}
	lookup := llm.ToolSpec{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}
	loop := &toolloop.Loop{
		Stage:  spec.StageResearch,
		Prompt: "look",
		Tools: []toolloop.Tool{
			{ToolSpec: lookup, Prompt: prompt.Content(guidance)},
			{ToolSpec: lookup, Prompt: prompt.Content(guidance)},
		},
	}
	feed := &Feed{monitor: NewMonitor(nil, ""), role: spec.Scout, model: "antigravity/some-model"}
	if _, err := RunLoop(t.Context(), agents, feed, loop); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(got, guidance); n != 1 {
		t.Fatalf("worker system prompt holds the tool prompt %d times; want 1, since a prompt shared by two tools is joined once", n)
	}
}
