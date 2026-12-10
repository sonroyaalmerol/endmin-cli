package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

func TestLoopRunsTheBuiltinTools(t *testing.T) {
	workspace := t.TempDir()
	steps := []struct {
		tool string
		args string
	}{
		{llm.WriteToolName, `{"path":"pkg/a.txt","content":"alpha\nbeta\nalpha\n"}`},
		{llm.ReadToolName, `{"path":"pkg/a.txt","offset":2,"limit":1}`},
		{llm.EditToolName, `{"path":"pkg/a.txt","old":"beta","new":"gamma"}`},
		{llm.GrepToolName, `{"pattern":"alpha","path":"pkg"}`},
		{llm.FindToolName, `{"pattern":"*.txt","path":"pkg"}`},
		{llm.ListToolName, `{"path":"pkg"}`},
		{llm.BashToolName, `{"command":"printf out; printf err >&2; exit 3"}`},
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, pipeline.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(len(steps)))
	if len(results) != len(steps) {
		t.Fatalf("tool results = %d, want %d", len(results), len(steps))
	}
	for index, want := range map[int]string{
		0: "wrote pkg/a.txt (17 bytes)",
		1: "beta",
		2: "edited pkg/a.txt (1 replacement(s))",
		3: "pkg/a.txt:1: alpha",
		4: "pkg/a.txt",
		5: "a.txt",
		6: "exit code: 3",
	} {
		if !strings.Contains(results[index], want) {
			t.Errorf("result %d = %q, want %q", index, results[index], want)
		}
	}
	if !strings.Contains(results[3], "pkg/a.txt:3: alpha") {
		t.Errorf("grep result = %q", results[3])
	}
	if !strings.Contains(results[6], "out") || !strings.Contains(results[6], "err") {
		t.Errorf("bash result = %q", results[6])
	}
	data, err := os.ReadFile(filepath.Join(workspace, "pkg", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\ngamma\nalpha\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestLoopRejectsAnAmbiguousEdit(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("x\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("edit", llm.EditToolName, `{"path":"a.txt","old":"x","new":"y"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, pipeline.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "occurs 2 times") {
		t.Fatalf("tool results = %v", results)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "x\nx\n" {
		t.Fatalf("file = %q, want it unchanged", data)
	}
}

func indexString(index int) string {
	return "call_" + string(rune('a'+index))
}

func TestWorkspaceTools(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, err := llm.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(tools))
	index := make(map[string]llm.Tool, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
		index[tool.Name] = tool
	}
	want := []string{
		llm.ReadToolName,
		llm.ListToolName,
		llm.GrepToolName,
		llm.FindToolName,
		llm.EditToolName,
		llm.WriteToolName,
		llm.BashToolName,
		llm.ReadFileToolName,
		llm.GlobFilesToolName,
		llm.GrepSearchToolName,
		llm.EditFileToolName,
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	out, err := index[llm.ReadToolName].Run(context.Background(), json.RawMessage(`{"path":"a.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "alpha") {
		t.Fatalf("read = %q", out)
	}
	if _, err := index[llm.ReadToolName].Run(context.Background(), json.RawMessage(`{"path":"../outside.txt"}`)); !errors.Is(err, llm.ErrPathEscape) {
		t.Fatalf("escape error = %v", err)
	}
	if _, err := llm.WorkspaceTools(filepath.Join(parent, "missing")); !errors.Is(err, llm.ErrNoWorkspace) {
		t.Fatalf("missing root error = %v", err)
	}
}
