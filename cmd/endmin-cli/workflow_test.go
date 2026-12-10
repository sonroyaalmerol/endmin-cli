package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/knowledge"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type treeFile struct {
	data string
	mode fs.FileMode
}

func legacyFixture(t *testing.T) (string, string, map[string]string) {
	t.Helper()
	agentDir := t.TempDir()
	workspace := filepath.Join(agentDir, "workflows", "workflow")
	runDir := filepath.Join(workspace, "runs", "run-legacy")
	files := map[string]string{
		filepath.Join(runDir, ".run"):                                         "",
		filepath.Join(runDir, "cwd.txt"):                                      "/repo",
		filepath.Join(runDir, "task.md"):                                      "Keep retries bounded\n",
		filepath.Join(runDir, "prior.md"):                                     "Earlier findings\n",
		filepath.Join(runDir, "state.json"):                                   `{"sessionId":"sess-1","stage":1}`,
		filepath.Join(runDir, "01_research", "output", "research.md"):         "# Findings\n\n## Evidence\n\nretry.go:4\n",
		filepath.Join(runDir, "01_research", "output", "research.md.outcome"): "advance\n",
		filepath.Join(workspace, "workers", "review.md"):                      "LEGACY REVIEW CONTRACT.\n",
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(files[name]), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return agentDir, workspace, files
}

func readTree(t *testing.T, root string) map[string]treeFile {
	t.Helper()
	out := make(map[string]treeFile)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = treeFile{data: string(data), mode: info.Mode().Perm()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWorkflowExportMatchesImportedLegacyTree(t *testing.T) {
	agentDir, workspace, _ := legacyFixture(t)
	store, err := workflow.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	docs := []knowledge.Doc{{
		Stage:    "research",
		File:     "01_research/output/research.md",
		Markdown: "# Findings\n\n## Evidence\n\nretry.go:4\n",
	}}
	if _, err := knowledge.NewIndexer(store.DB()).Index(context.Background(), "run-legacy", "/repo", docs); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	if err := run([]string{"workflow", "export", "--all", "--agent-dir", agentDir, out}); err != nil {
		t.Fatal(err)
	}
	want := readTree(t, filepath.Join(workspace, "runs"))
	got := readTree(t, filepath.Join(out, "runs"))
	if len(want) == 0 {
		t.Fatal("fixture has no run files")
	}
	if len(got) != len(want) {
		t.Fatalf("exported %d files, want %d: %v", len(got), len(want), got)
	}
	for name, expected := range want {
		actual, ok := got[name]
		if !ok {
			t.Fatalf("export is missing %s", name)
		}
		if actual.data != expected.data || actual.mode != expected.mode {
			t.Fatalf("%s = %q %v, want %q %v", name, actual.data, actual.mode, expected.data, expected.mode)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "runs", "run-legacy", "knowledge")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("default export must skip the knowledge overlay: %v", err)
	}

	withKnowledge := t.TempDir()
	if err := run([]string{"workflow", "export", "--all", "--knowledge", "--agent-dir", agentDir, withKnowledge}); err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(withKnowledge, "runs", "run-legacy", "knowledge", "index.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(index), "retry.go") {
		t.Fatalf("knowledge index = %q, want the file citation", index)
	}
}

func TestWorkflowExportSingleRunAndOverwriteRefusal(t *testing.T) {
	agentDir, workspace, _ := legacyFixture(t)
	out := t.TempDir()
	if err := run([]string{"workflow", "export", "--agent-dir", agentDir, "run-legacy", out}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "runs", "run-legacy", "task.md")); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"workflow", "export", "--agent-dir", agentDir, "runs/run-legacy", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"workflow", "export", "--agent-dir", agentDir, "run-legacy", out})
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second export = %v, want an overwrite refusal", err)
	}
	if err := run([]string{"workflow", "export", "--agent-dir", agentDir, "missing", t.TempDir()}); err == nil {
		t.Fatal("exporting a missing run must fail")
	}
	workers := filepath.Join(workspace, "workers", "review.md")
	if _, err := os.Stat(workers); err != nil {
		t.Fatalf("legacy worker file must stay on disk: %v", err)
	}
}

func TestWorkflowLsAndCat(t *testing.T) {
	agentDir, workspace, files := legacyFixture(t)
	store, err := workflow.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	runDir := filepath.Join(workspace, "runs", "run-legacy")

	listing, err := listVirtual(store, "runs")
	if err != nil {
		t.Fatal(err)
	}
	if listing != "run-legacy/\n" {
		t.Fatalf("ls runs = %q", listing)
	}
	listing, err = listVirtual(store, runDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".run\n", "01_research/\n", "cwd.txt\n", "task.md\n"} {
		if !strings.Contains(listing, name) {
			t.Fatalf("ls %s = %q, missing %q", runDir, listing, name)
		}
	}
	fileListing, err := listVirtual(store, filepath.Join(runDir, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	if fileListing != "runs/run-legacy/task.md\n" {
		t.Fatalf("ls task.md = %q", fileListing)
	}

	absolute := filepath.Join(runDir, "task.md")
	for _, raw := range []string{absolute, "runs/run-legacy/task.md"} {
		data, err := catVirtual(store, raw)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != files[absolute] {
			t.Fatalf("cat %q = %q, want %q", raw, data, files[absolute])
		}
	}
	if _, err := catVirtual(store, runDir); err == nil {
		t.Fatal("cat on a directory must fail")
	}
	if _, err := catVirtual(store, filepath.Join(workspace, "runs", "run-missing", "task.md")); err == nil {
		t.Fatal("cat on a missing file must fail")
	}
}

func TestWorkflowInvalidArguments(t *testing.T) {
	agentDir := t.TempDir()
	cases := [][]string{
		{"workflow"},
		{"workflow", "bogus"},
		{"workflow", "export"},
		{"workflow", "export", "--all"},
		{"workflow", "export", "--all", "run-legacy", "dir"},
		{"workflow", "export", "one", "two", "three"},
		{"workflow", "ls"},
		{"workflow", "cat"},
		{"workflow", "ls", "--agent-dir", agentDir, "../escape"},
		{"workflow", "cat", "--agent-dir", agentDir, ".."},
		{"workflow", "ls", "--agent-dir", agentDir, "/definitely/not/virtual"},
	}
	for _, args := range cases {
		if err := run(args); err == nil {
			t.Fatalf("%v must fail", args)
		}
	}
}

func TestResolveAgentDirMatchesCoreDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("ENDMIN_DIR", dir)
	want, err := core.DefaultAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	want, err = filepath.Abs(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveAgentDir("")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("resolveAgentDir() = %q, want %q", got, want)
	}
	store, err := openWorkflowStore("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	if store.AgentDir != want {
		t.Fatalf("store agent dir = %q, want %q", store.AgentDir, want)
	}
	flagDir := filepath.Join(t.TempDir(), "flag")
	got, err = resolveAgentDir(flagDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != flagDir {
		t.Fatalf("resolveAgentDir(%q) = %q", flagDir, got)
	}
}
