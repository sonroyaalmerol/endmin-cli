package llm_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

func TestWorkspaceMountServesTheStoreReadOnly(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	db, err := workflowdb.Open(filepath.Join(agentDir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fsys, err := vfs.New(db, prefix, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	taskPath := filepath.Join(prefix, "runs", "run-abc123", "task.md")
	if err := fsys.WriteFile(taskPath, []byte("alpha\nbeta\nalpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	steps := []struct {
		tool string
		args string
	}{
		{llm.ReadFileToolName, fmt.Sprintf(`{"path":%q,"offset":2,"limit":1}`, taskPath)},
		{llm.ListToolName, fmt.Sprintf(`{"path":%q}`, filepath.Dir(taskPath))},
		{llm.GrepSearchToolName, fmt.Sprintf(`{"pattern":"beta","path":%q}`, filepath.Join(prefix, "runs"))},
		{llm.GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.md","path":%q}`, filepath.Join(prefix, "runs", "run-abc123"))},
		{llm.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"alpha","new":"gamma"}`, taskPath)},
		{llm.WriteToolName, fmt.Sprintf(`{"path":%q,"content":"gone"}`, taskPath)},
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, pipeline.StageDiscover, func(l *llm.Loop) {
		l.Gate = llm.AllowAll
		l.Mount = llm.WithMount(prefix, fsys)
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(len(steps)))
	if len(results) != len(steps) {
		t.Fatalf("tool results = %d, want %d", len(results), len(steps))
	}
	for index, want := range map[int]string{
		0: "beta",
		1: "task.md",
		2: "task.md:2:beta",
		3: "task.md",
		4: "read-only",
		5: "read-only",
	} {
		if !strings.Contains(results[index], want) {
			t.Errorf("result %d = %q, want %q", index, results[index], want)
		}
	}
	data, err := fsys.ReadFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\nbeta\nalpha\n" {
		t.Fatalf("mounted file changed: %q", data)
	}
}
