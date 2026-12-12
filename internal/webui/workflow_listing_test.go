package webui

import (
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestWorkflowRunFilesListsKnowledgeWithoutContent(t *testing.T) {
	_, _, dir := newTestServer(t)
	store, err := workflow.Open(dir)
	if err != nil {
		t.Fatalf("workflow.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("workflow store close: %v", err)
		}
	})
	id, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: dir, Task: "list knowledge"})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	body := "# Knowledge\nentity body\n"
	if err := store.WriteFile(filepath.Join(root, "knowledge", "entities", "retry.md"), []byte(body), 0o640); err != nil {
		t.Fatalf("write knowledge: %v", err)
	}

	files, err := workflowRunFiles(store, id, true)
	if err != nil {
		t.Fatalf("workflowRunFiles: %v", err)
	}
	want := "runs/" + id + "/knowledge/entities/retry.md"
	found := false
	for _, file := range files {
		if file.Key != want {
			continue
		}
		found = true
		if file.Size != int64(len(body)) {
			t.Fatalf("knowledge size = %d, want %d", file.Size, len(body))
		}
		if file.Mode == "" {
			t.Fatal("knowledge mode is empty")
		}
	}
	if !found {
		t.Fatalf("workflowRunFiles missing %q in %+v", want, files)
	}

	entries, err := workflowRunEntries(store, id, true)
	if err != nil {
		t.Fatalf("workflowRunEntries: %v", err)
	}
	for _, entry := range entries {
		if entry.Path == want && string(entry.Data) != body {
			t.Fatalf("export entry lost content: %q", string(entry.Data))
		}
	}
}
