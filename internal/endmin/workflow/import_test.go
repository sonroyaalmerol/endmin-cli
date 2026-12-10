package workflow

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyImportIsByteIdenticalAndKeepsFiles(t *testing.T) {
	agentDir := t.TempDir()
	legacy := filepath.Join(agentDir, "workflows", "workflow")
	runDir := filepath.Join(legacy, "runs", "run-legacy")
	files := map[string]string{
		filepath.Join(runDir, "cwd.txt"):                                      "/repo",
		filepath.Join(runDir, "task.md"):                                      "Keep retries bounded\n",
		filepath.Join(runDir, "state.json"):                                   `{"sessionId":"sess-1","stage":1}`,
		filepath.Join(runDir, "01_research", "output", "research.md"):         "# Findings\n\n## Evidence\n\nretry.go:4\n",
		filepath.Join(runDir, "01_research", "output", "research.md.outcome"): "advance\n",
		filepath.Join(legacy, "workers", "review.md"):                         "LEGACY REVIEW CONTRACT.\n",
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	store, err := Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	for path, body := range files {
		data, err := store.ReadFile(path)
		if err != nil || string(data) != body {
			t.Fatalf("imported %s = %q, %v, want %q", path, data, err, body)
		}
		info, err := store.Stat(path)
		if err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("%s mode = %v, %v, want 0640", path, info, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("legacy file %s must stay on disk: %v", path, err)
		}
	}

	if err := os.WriteFile(filepath.Join(runDir, "task.md"), []byte("changed on disk\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	reopened := New(agentDir)
	data, err := reopened.ReadFile(filepath.Join(runDir, "task.md"))
	if err != nil || string(data) != files[filepath.Join(runDir, "task.md")] {
		t.Fatalf("reopen re-imported legacy files: %q, %v", data, err)
	}
}

func TestImportLeavesAnAbsentWorkspaceEmpty(t *testing.T) {
	agentDir := t.TempDir()
	store := New(agentDir)
	if _, err := os.Stat(store.Workspace()); !os.IsNotExist(err) {
		t.Fatalf("workspace must stay absent: %v", err)
	}
	if _, err := store.Stat(store.Workspace() + "/runs"); !os.IsNotExist(err) {
		t.Fatalf("no runs expected: %v", err)
	}
}
