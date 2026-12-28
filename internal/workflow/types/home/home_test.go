package home

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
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

func TestOneRequestChangesAFewFilesAtMost(t *testing.T) {
	dir := t.TempDir()
	kit, err := toolkit.NewDriver(nil, toolkit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Driver{Driver: kit, cwd: func() string { return dir }}
	edit := func(tool, path string) *adapter.Block {
		block, _ := d.OnToolCall(context.Background(), adapter.ToolCallEvent{ToolName: tool, Input: map[string]any{"path": path}})
		return block
	}
	for i, path := range []string{"a.go", "b.go", "c.go"} {
		if block := edit([]string{"edit", "write_file", "edit_file"}[i], path); block != nil {
			t.Fatalf("change %d refused: %+v", i, block)
		}
	}
	if block := edit("edit", filepath.Join(dir, "a.go")); block != nil {
		t.Fatalf("a file already changed counts once: %+v", block)
	}
	if block := edit("write", "d.go"); block == nil || !strings.Contains(block.Reason, StartName) {
		t.Fatalf("a fourth file must point at %s: %+v", StartName, block)
	}
	if block := edit("read_file", "e.go"); block != nil {
		t.Fatalf("reads are not counted: %+v", block)
	}
	d.OnInput(context.Background(), adapter.InputEvent{Text: "next request"})
	if block := edit("write", "d.go"); block != nil {
		t.Fatalf("a new request starts its count again: %+v", block)
	}
}

func TestAListOfEditsCountsEachOfItsFiles(t *testing.T) {
	kit, err := toolkit.NewDriver(nil, toolkit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	d := &Driver{Driver: kit, cwd: func() string { return dir }}
	edit := func(paths ...string) *adapter.Block {
		edits := make([]any, len(paths))
		for i, path := range paths {
			edits[i] = map[string]any{"path": path}
		}
		block, _ := d.OnToolCall(t.Context(), adapter.ToolCallEvent{ToolName: toolloop.EditFileToolName, Input: map[string]any{"edits": edits}})
		return block
	}
	if block := edit("a.go", "b.go", "c.go", "d.go"); block == nil {
		t.Fatal("four files in one call were allowed, want them refused like four calls")
	}
	if block := edit("a.go", "b.go", "a.go", "c.go"); block != nil {
		t.Fatalf("three files refused: %+v, want a refused call to count nothing and a file to count once", block)
	}
	if block := edit("a.go", "d.go"); block == nil {
		t.Fatal("a fourth file beside a changed one was allowed")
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
	} {
		if !slices.Contains(typ.Tools, want) {
			t.Fatalf("home Tools = %v, lack %q", typ.Tools, want)
		}
		if !slices.Contains(known, want) || !slices.Contains(active, want) {
			t.Fatalf("home known=%v active=%v, want %q offered", known, active, want)
		}
	}
}
