package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestTheNextWorkerHearsThatTheLastOneWroteTooMuch(t *testing.T) {
	monitor := NewMonitor(nil, "")
	var prompts []string
	answers := []string{strings.Repeat("x", spec.DefaultOutputMaxBytes+1), "short", "short"}
	agents := func(_ context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
		prompts = append(prompts, loop.Prompt)
		return spec.StageOutput{Stage: spec.StageResearch, Outcome: spec.OutcomeAdvance, Markdown: answers[len(prompts)-1]}, nil
	}
	for range answers {
		feed := &Feed{monitor: monitor, role: spec.Scout, model: "antigravity/some-model"}
		if _, err := RunLoop(t.Context(), agents, feed, &toolloop.Loop{Stage: spec.StageResearch, Prompt: "look"}); err != nil {
			t.Fatal(err)
		}
	}
	if prompts[0] != "look" || !strings.Contains(prompts[1], "over its limit") || prompts[2] != "look" {
		t.Fatalf("prompts = %q", prompts)
	}
}
