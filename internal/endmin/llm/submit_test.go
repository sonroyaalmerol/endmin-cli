package llm_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

func TestLoopForcesASubmitAfterPlainText(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return textReply("I am done thinking.")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDiscover, nil)
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != pipeline.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	if srv.count() != 2 {
		t.Fatalf("requests = %d, want 2", srv.count())
	}
	choice, ok := srv.request(1)["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" {
		t.Fatalf("tool_choice = %v", srv.request(1)["tool_choice"])
	}
	function, _ := choice["function"].(map[string]any)
	if function["name"] != llm.SubmitToolName {
		t.Fatalf("forced tool = %v, want %s", function["name"], llm.SubmitToolName)
	}
	if srv.request(0)["tool_choice"] != "auto" {
		t.Fatalf("the first call must let the model choose: %v", srv.request(0)["tool_choice"])
	}
}

func TestLoopRepairsAnInvalidSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return submitReply("## Findings\nonly findings\n", "advance")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 {
		t.Fatalf("tool results = %v", results)
	}
	for _, want := range []string{"missing heading \"Paths\"", "Findings", "Paths"} {
		if !strings.Contains(results[0], want) {
			t.Fatalf("repair text = %q, want %q", results[0], want)
		}
	}
}

func TestLoopRejectsADisallowedOutcome(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return submitReply("## Approach\nA\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "done")
		}
		return submitReply("## Approach\nA\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDesign, nil)
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != pipeline.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "outcome \"done\" not allowed") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopStopsAfterTheRepairBudget(t *testing.T) {
	srv, hts := newScript(t, func(int, map[string]any) string {
		return submitReply("## Findings\nonly findings\n", "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDiscover, nil)
	_, err := loop.Run(context.Background())
	if !errors.Is(err, pipeline.ErrInvalidOutput) {
		t.Fatalf("err = %v, want pipeline.ErrInvalidOutput", err)
	}
	if srv.count() != 3 {
		t.Fatalf("requests = %d, want 3 (two repairs then a stop)", srv.count())
	}
}

func TestLoopRejectsAMalformedSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("bad", llm.SubmitToolName, `{"markdown":42}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "arguments are not valid") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopReturnsUnknownToolCallsToTheModel(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("unknown", "teleport", `{}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), pipeline.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], llm.ErrUnknownTool.Error()) {
		t.Fatalf("tool results = %v", results)
	}
}
