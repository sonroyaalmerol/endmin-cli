package worker_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// advised runs calls in a worker of its own and returns the notes on each.
func advised(t *testing.T, engine *hindsight.Engine, result string, failed bool, tool string, calls ...string) []string {
	t.Helper()
	var notes []string
	cfg := worker.Config{
		Role: spec.Technician, Models: []string{"antigravity/gemini-x"}, Client: &llm.Client{}, Stage: spec.StageOperate,
		Monitor: worker.NewMonitor(nil, "").Learning(func() *hindsight.Engine { return engine }),
		Tools:   []toolkit.Tool{{Spec: adapter.ToolSpec{Name: codegraph.CodeDefinitionTool}}, {Spec: adapter.ToolSpec{Name: codegraph.CodeCallersTool}}},
		AgentLoop: func(_ context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
			for _, args := range calls {
				refusal, after := loop.Advise(tool, json.RawMessage(args))
				if refusal != "" {
					t.Errorf("refused: %s", refusal)
					continue
				}
				notes = append(notes, after(result, failed))
			}
			return spec.StageOutput{Outcome: spec.OutcomeDone}, nil
		},
	}
	if _, _, err := worker.Run(t.Context(), cfg, "task", nil); err != nil {
		t.Fatal(err)
	}
	return notes
}

func TestWhatWorkersLearnFromFailuresWarnsLaterWorkers(t *testing.T) {
	engine, err := hindsight.Open(t.TempDir(), "repo")
	if err != nil {
		t.Fatal(err)
	}
	call := `{"command":"deploy web"}`
	for range 2 {
		notes := advised(t, engine, "error: missing target", true, "run_program", call, call, call)
		if !strings.Contains(notes[2], "change approach") {
			t.Fatalf("notes = %q, want the third failure called out", notes)
		}
	}
	if notes := advised(t, engine, "deployed", false, "run_program", call); !strings.Contains(notes[0], "missing target") {
		t.Fatalf("notes = %q, want the lesson of the earlier workers", notes)
	}
}

func TestAWorkerSearchingForOneNameIsToldOfTheCodeGraph(t *testing.T) {
	search := `{"pattern":"RunLoop"}`
	notes := advised(t, nil, "core/a.go:1:RunLoop", false, toolloop.GrepSearchToolName, search, search, search)
	if notes[0] != "" || !strings.Contains(notes[2], codegraph.CodeDefinitionTool) {
		t.Fatalf("notes = %q, want advice on the third search only", notes)
	}
}
