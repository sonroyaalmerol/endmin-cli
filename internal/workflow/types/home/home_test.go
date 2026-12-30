package home

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

var workflows = []adapter.Type{
	{Name: "coding", Title: "Coding", Description: "Changes to software.", Entries: []adapter.Entry{{Name: "research", Description: "facts are missing"}, {Name: "design", Description: "an approach must be chosen"}}},
	{Name: "ops", Title: "Ops", Description: "Operating live systems."},
}

func TestHomeReviewsCheckTheClaimAndTheEvidence(t *testing.T) {
	text := Type(workflows).Prompt.String()
	for _, want := range []string{"passing control", "which revision", "reproduced failures from predictions"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing review guidance about %q", want)
		}
	}
}

func TestThePromptNamesEachWorkflow(t *testing.T) {
	text := Type(workflows).Prompt.String()
	for _, want := range []string{"- coding (Coding): Changes to software. Entries: research, when facts are missing; design, when an approach must be chosen.", "- ops (Ops): Operating live systems.", "`workflow_start`"} {
		if !strings.Contains(text, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
}

// Home describes the harness from what it is: asked about itself, it once
// called model choice manual and a reviewer missing.
func TestThePromptDescribesEveryModelRole(t *testing.T) {
	text := Type(workflows).Prompt.String()
	for _, role := range spec.AllRoles {
		s := role.Spec()
		if want := "- " + s.Label + " (" + string(s.Scope) + "): " + s.Hint; !strings.Contains(text, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
}

func TestHomeHoldsARequestToAFewFiles(t *testing.T) {
	d, err := Type(workflows).New(adapter.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	edits := make([]any, written.Limits.EditFiles+1)
	for i := range edits {
		edits[i] = map[string]any{"path": filepath.Join(t.TempDir(), "a.go")}
	}
	block, _ := d.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: toolloop.EditFileToolName, Input: map[string]any{"edits": edits}})
	if block == nil || !strings.Contains(block.Reason, StartName) {
		t.Fatalf("block = %+v, want it to point at %s", block, StartName)
	}
}

func TestHomeOffersWaitUntil(t *testing.T) {
	typ := Type(workflows)
	known, active := typ.ToolSets(typ.Describe(spec.ModelConfig{}))
	for _, offered := range [][]string{known, active} {
		if !slices.Contains(offered, toolloop.WaitUntilToolName) {
			t.Fatalf("home offers %v, want %s", offered, toolloop.WaitUntilToolName)
		}
	}
}

func TestHomeOffersEveryCodeGraphTool(t *testing.T) {
	typ := Type(workflows)
	desc := typ.Describe(spec.ModelConfig{})
	known, active := typ.ToolSets(desc)
	for _, want := range []string{
		codegraphtools.GetSymbolsTool,
		codegraphtools.CodeSymbolsTool,
		codegraphtools.CodeDefinitionTool,
		codegraphtools.CodeCallersTool,
		codegraphtools.CodeCalleesTool,
		codegraphtools.CodeImpactTool,
		codegraphtools.CodeDependencyTool,
		codegraphtools.CodeLeftoversTool,
	} {
		if !slices.Contains(typ.Tools, want) {
			t.Fatalf("home Tools = %v, lack %q", typ.Tools, want)
		}
		if !slices.Contains(known, want) || !slices.Contains(active, want) {
			t.Fatalf("home known=%v active=%v, want %q offered", known, active, want)
		}
	}
}
