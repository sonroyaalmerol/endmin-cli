package limits

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
)

func TestOneRequestChangesAFewFilesAtMost(t *testing.T) {
	dir := t.TempDir()
	g := New(manifest.Limits{EditFiles: 3}, func() string { return dir })
	edit := func(tool, path string) *adapter.Block {
		return g.Check(t.Context(), adapter.ToolCallEvent{ToolName: tool, Input: map[string]any{"path": path}})
	}
	for i, path := range []string{"a.go", "b.go", "c.go"} {
		if block := edit([]string{"edit", "write_file", "edit_file"}[i], path); block != nil {
			t.Fatalf("change %d refused: %+v", i, block)
		}
	}
	if block := edit("edit", filepath.Join(dir, "a.go")); block != nil {
		t.Fatalf("a file already changed counts once: %+v", block)
	}
	if block := edit("write", "d.go"); block == nil || !strings.Contains(block.Reason, workflow.StartTool) {
		t.Fatalf("a fourth file must point at %s: %+v", workflow.StartTool, block)
	}
	if block := edit("read_file", "e.go"); block != nil {
		t.Fatalf("reads are not counted: %+v", block)
	}
	g.Request()
	if block := edit("write", "d.go"); block != nil {
		t.Fatalf("a new request starts its count again: %+v", block)
	}
}

func TestAListOfEditsCountsEachOfItsFiles(t *testing.T) {
	dir := t.TempDir()
	g := New(manifest.Limits{EditFiles: 3}, func() string { return dir })
	edit := func(paths ...string) *adapter.Block {
		edits := make([]any, len(paths))
		for i, path := range paths {
			edits[i] = map[string]any{"path": path}
		}
		return g.Check(t.Context(), adapter.ToolCallEvent{ToolName: toolloop.EditFileToolName, Input: map[string]any{"edits": edits}})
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

func TestARefusedToolIsRefusedUnderEachOfItsNames(t *testing.T) {
	g := New(manifest.Limits{Refuse: map[string]string{toolloop.RunProgramToolName: "use the ops tools"}}, nil)
	for _, name := range []string{"run_program", "bash", "run_shell_command", "shell"} {
		if block := g.Check(t.Context(), adapter.ToolCallEvent{ToolName: name}); block == nil || block.Reason != "use the ops tools" {
			t.Errorf("%s: %+v, want it refused with the reason", name, block)
		}
	}
	if block := g.Check(t.Context(), adapter.ToolCallEvent{ToolName: "read_file"}); block != nil {
		t.Errorf("read_file refused: %+v", block)
	}
}

func TestReadOnlyScriptsMayNotAskToWrite(t *testing.T) {
	g := New(manifest.Limits{ReadOnlyScripts: "scripts only read"}, nil)
	for _, tc := range []struct {
		input   map[string]any
		refused bool
	}{
		{map[string]any{"script": "x"}, false},
		{map[string]any{"write": false}, false},
		{map[string]any{"write": true}, true},
		{map[string]any{"Write": "yes"}, true},
	} {
		block := g.Check(t.Context(), adapter.ToolCallEvent{ToolName: toolloop.RunScriptToolName, Input: tc.input})
		if (block != nil) != tc.refused {
			t.Errorf("%v: %+v, want refused %t", tc.input, block, tc.refused)
		}
	}
}

func TestNoGuardAllowsAll(t *testing.T) {
	var g *Guard
	g.Request()
	if block := g.Check(t.Context(), adapter.ToolCallEvent{ToolName: "write"}); block != nil {
		t.Fatalf("refused: %+v", block)
	}
}
