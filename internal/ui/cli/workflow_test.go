package cli

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

type treeFile struct {
	data string
	mode fs.FileMode
}

func storeFixture(t *testing.T) (string, string, map[string]string) {
	t.Helper()
	agentDir := t.TempDir()
	workspace := filepath.Join(agentDir, "workflows", "workflow")
	runDir := filepath.Join(workspace, "runs", "run-abc123")
	files := map[string]string{
		filepath.Join(runDir, ".run"):                                         "",
		filepath.Join(runDir, "cwd.txt"):                                      "/repo",
		filepath.Join(runDir, "task.md"):                                      "Keep retries bounded\n",
		filepath.Join(runDir, "state.json"):                                   `{"sessionId":"sess-1","stage":1}`,
		filepath.Join(runDir, "01_research", "output", "research.md"):         "# Findings\n\n## Evidence\n\nretry.go:4\n",
		filepath.Join(runDir, "01_research", "output", "research.md.outcome"): "advance\n",
		filepath.Join(workspace, "workers", "review.md"):                      "Review contract.\n",
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	store, err := workflow.Open(agentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]workflow.VFSEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, workflow.VFSEntry{Path: name, Data: []byte(files[name]), Mode: 0o640})
	}
	if err := store.FS.WriteTree(entries); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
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

func TestWorkflowExportMatchesStoredTree(t *testing.T) {
	agentDir, workspace, files := storeFixture(t)
	store, err := workflow.Open(agentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	if err := Workflow([]string{"export", "--all", "--agent-dir", agentDir, out}); err != nil {
		t.Fatal(err)
	}
	runs := filepath.Join(workspace, "runs")
	want := make(map[string]treeFile)
	for path, body := range files {
		rel, err := filepath.Rel(runs, path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(rel, "..") {
			continue
		}
		want[filepath.ToSlash(rel)] = treeFile{data: body, mode: 0o640}
	}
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
		if actual.data != expected.data || (runtime.GOOS != "windows" && actual.mode != expected.mode) {
			t.Fatalf("%s = %q %v, want %q %v", name, actual.data, actual.mode, expected.data, expected.mode)
		}
	}
}

func TestWorkflowExportSingleRunAndOverwriteRefusal(t *testing.T) {
	agentDir, _, _ := storeFixture(t)
	out := t.TempDir()
	if err := Workflow([]string{"export", "--agent-dir", agentDir, "run-abc123", out}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "runs", "run-abc123", "task.md")); err != nil {
		t.Fatal(err)
	}
	if err := Workflow([]string{"export", "--agent-dir", agentDir, "runs/run-abc123", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	err := Workflow([]string{"export", "--agent-dir", agentDir, "run-abc123", out})
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second export = %v, want an overwrite refusal", err)
	}
	if err := Workflow([]string{"export", "--agent-dir", agentDir, "missing", t.TempDir()}); err == nil {
		t.Fatal("exporting a missing run must fail")
	}
}

func TestWorkflowLsAndCat(t *testing.T) {
	agentDir, workspace, files := storeFixture(t)
	store, err := workflow.Open(agentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	runDir := filepath.Join(workspace, "runs", "run-abc123")

	listing, err := listVirtual(store, "runs")
	if err != nil {
		t.Fatal(err)
	}
	if listing != "run-abc123/\n" {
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
	if fileListing != "runs/run-abc123/task.md\n" {
		t.Fatalf("ls task.md = %q", fileListing)
	}

	absolute := filepath.Join(runDir, "task.md")
	for _, raw := range []string{absolute, "runs/run-abc123/task.md"} {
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
		{},
		{"bogus"},
		{"export"},
		{"export", "--all"},
		{"export", "--all", "run-abc123", "dir"},
		{"export", "one", "two", "three"},
		{"ls"},
		{"cat"},
		{"ls", "--agent-dir", agentDir, "../escape"},
		{"cat", "--agent-dir", agentDir, ".."},
		{"ls", "--agent-dir", agentDir, "/definitely/not/virtual"},
	}
	for _, args := range cases {
		if err := Workflow(args); err == nil {
			t.Fatalf("%v must fail", args)
		}
	}
}

func captureWorkflowStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := fn()
	os.Stdout = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(data), runErr
}

func writeManifest(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeProjectMCPManifest(t *testing.T) (string, string) {
	t.Helper()
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".endmin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, filepath.Join(project, ".endmin"), "mcp.yaml", "mcpServers:\n  project-srv:\n    command: project-mcp\n")
	path := writeManifest(t, project, "flow.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: mcp-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [mcp:project-srv:run]\n")
	return project, path
}

func TestWorkflowValidateAcceptsYAMLAndJSONManifests(t *testing.T) {
	dir := t.TempDir()
	yamlPath := writeManifest(t, dir, "release.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: release-check\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        prompt: Summarize the change.\n")
	jsonPath := writeManifest(t, dir, "json.workflow.json", `{"document":{"dsl":"1.0.0","name":"json-flow"},"do":[{"work":{"call":"endmin:stage","with":{"prompt":"Summarize the change."}}}]}`)
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", yamlPath, jsonPath})
	})
	if err != nil {
		t.Fatalf("validate rejected valid manifests: %v", err)
	}
	for _, path := range []string{yamlPath, jsonPath} {
		if want := "valid: " + path + "\n"; !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want it to contain %q", out, want)
		}
	}
}

func TestWorkflowValidateRejectsInvalidManifests(t *testing.T) {
	base := "document:\n  dsl: 1.0.0\n  name: flow\n"
	tests := []struct {
		name     string
		manifest string
		want     []string
	}{
		{
			name:     "invalid yaml",
			manifest: "document: [\n",
			want:     []string{"yaml"},
		},
		{
			name:     "unknown tool",
			manifest: base + "do:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [not_a_tool]\n",
			want:     []string{"unknown tool", "not_a_tool"},
		},
		{
			name:     "mutating tool on read_only stage",
			manifest: base + "do:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [write]\n        read_only: true\n",
			want:     []string{"read_only", "write"},
		},
		{
			name:     "non-canonical workflow name",
			manifest: "document:\n  dsl: 1.0.0\n  name: Bad-Name\ndo:\n  - work:\n      call: endmin:stage\n",
			want:     []string{"Bad-Name", "lowercase"},
		},
		{
			name:     "non-canonical step name",
			manifest: base + "do:\n  - Work:\n      call: endmin:stage\n",
			want:     []string{"Work", "lowercase"},
		},
		{
			name:     "non-canonical step name inside try do",
			manifest: base + "do:\n  - attempt:\n      try:\n        do:\n          - Inner:\n              call: endmin:stage\n",
			want:     []string{"Inner", "lowercase"},
		},
		{
			name:     "non-canonical step name inside catch do",
			manifest: base + "do:\n  - attempt:\n      try:\n        do:\n          - work:\n              call: endmin:stage\n        catch:\n          - on: error\n            do:\n              - Handler:\n                  call: endmin:stage\n",
			want:     []string{"Handler", "lowercase"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeManifest(t, t.TempDir(), "flow.workflow.yaml", tt.manifest)
			out, err := captureWorkflowStdout(t, func() error {
				return Workflow([]string{"validate", path})
			})
			if err == nil {
				t.Fatalf("validate accepted %s manifest; want a non-nil error", tt.name)
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("error = %q, want it to name manifest path %q", err, path)
			}
			msg := strings.ReplaceAll(err.Error(), path, "")
			for _, want := range tt.want {
				if !strings.Contains(msg, want) {
					t.Fatalf("error = %q, want it to contain %q", err, want)
				}
			}
			if out != "" {
				t.Fatalf("stdout = %q for rejected manifest; want no valid line", out)
			}
		})
	}
}

func TestWorkflowValidateRejectsMissingFileAndMissingArgs(t *testing.T) {
	err := Workflow([]string{"validate"})
	if err == nil {
		t.Fatal("validate with no arguments must fail")
	}
	if !strings.Contains(err.Error(), "usage") || !strings.Contains(err.Error(), "validate") {
		t.Fatalf("error = %q, want the validate usage text", err)
	}
	missing := filepath.Join(t.TempDir(), "absent.workflow.yaml")
	err = Workflow([]string{"validate", missing})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("validate of missing file %q = %v, want an fs.ErrNotExist error", missing, err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("error = %q, want it to name missing path %q", err, missing)
	}
}

func TestWorkflowValidateReportsEveryFailure(t *testing.T) {
	dir := t.TempDir()
	validPath := writeManifest(t, dir, "good.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: good-flow\ndo:\n  - work:\n      call: endmin:stage\n")
	firstBadPath := writeManifest(t, dir, "first-bad.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: first-bad\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [first_nope]\n")
	secondBadPath := writeManifest(t, dir, "second-bad.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: second-bad\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [second_nope]\n")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", firstBadPath, validPath, secondBadPath})
	})
	if err == nil {
		t.Fatal("validate accepted a batch containing invalid manifests")
	}
	if want := "valid: " + validPath + "\n"; !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
	for _, bad := range []string{firstBadPath, secondBadPath} {
		if strings.Contains(out, bad) {
			t.Fatalf("stdout = %q, must not report invalid manifest %q as valid", out, bad)
		}
		if !strings.Contains(err.Error(), bad) {
			t.Fatalf("error = %q, want it to name invalid manifest %q", err, bad)
		}
	}
	for _, want := range []string{"first_nope", "second_nope"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain failure %q", err, want)
		}
	}
}

func TestWorkflowValidateRejectsMCPToolFromUnconfiguredServer(t *testing.T) {
	agentDir := t.TempDir()
	writeManifest(t, agentDir, "mcp.yaml", "mcpServers:\n  github:\n    command: github-mcp\n")
	path := writeManifest(t, t.TempDir(), "flow.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: mcp-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [mcp:missing:list_issues]\n")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", "--agent-dir", agentDir, path})
	})
	if !errors.Is(err, external.ErrServerNotFound) {
		t.Fatalf("validate error = %v; want external.ErrServerNotFound for unconfigured server", err)
	}
	if out != "" {
		t.Fatalf("stdout = %q for rejected manifest; want no valid line", out)
	}
}

func TestWorkflowValidateRejectsMCPToolOutsideServerAllowTools(t *testing.T) {
	agentDir := t.TempDir()
	writeManifest(t, agentDir, "mcp.yaml", "mcpServers:\n  github:\n    command: github-mcp\n    allow_tools: [list_issues]\n")
	path := writeManifest(t, t.TempDir(), "flow.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: mcp-flow\ndo:\n  - work:\n      call: endmin:stage\n      with:\n        tools: [mcp:github:create_issue]\n")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", "--agent-dir", agentDir, path})
	})
	if !errors.Is(err, external.ErrToolNotAllowed) {
		t.Fatalf("validate error = %v; want external.ErrToolNotAllowed for tool outside server allow_tools", err)
	}
	if out != "" {
		t.Fatalf("stdout = %q for rejected manifest; want no valid line", out)
	}
}

func TestWorkflowValidateAcceptsConfiguredMCPTools(t *testing.T) {
	agentDir := t.TempDir()
	writeManifest(t, agentDir, "mcp.yaml", "mcpServers:\n  github:\n    command: github-mcp\n    allow_tools: [list_issues]\n  docs:\n    command: docs-mcp\n")
	path := writeManifest(t, t.TempDir(), "flow.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: mcp-flow\ndo:\n  - list:\n      call: endmin:stage\n      with:\n        tools: [mcp:github:list_issues]\n  - search:\n      call: endmin:stage\n      with:\n        tools: [mcp:docs:search]\n")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", "--agent-dir", agentDir, path})
	})
	if err != nil {
		t.Fatalf("validate rejected configured MCP tools: %v", err)
	}
	if want := "valid: " + path + " (steps needing approval: list, search)\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

func TestWorkflowValidateListsStepsNeedingApproval(t *testing.T) {
	path := writeManifest(t, t.TempDir(), "approval.workflow.yaml", "document:\n  dsl: 1.0.0\n  name: approval-flow\ndo:\n  - review:\n      call: endmin:stage\n  - ship:\n      call: endmin:stage\n      with:\n        approval: true\n  - check:\n      call: endmin:stage\n      with:\n        tools: [read_file]\n")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", path})
	})
	if err != nil {
		t.Fatalf("validate rejected approval manifest: %v", err)
	}
	if want := "valid: " + path + " (steps needing approval: ship)\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

func TestWorkflowValidateIgnoresProjectMCPConfigWithoutOptIn(t *testing.T) {
	project, path := writeProjectMCPManifest(t)
	t.Chdir(project)
	t.Setenv("ENDMIN_ALLOW_PROJECT_MCP", "")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", "--agent-dir", t.TempDir(), path})
	})
	if !errors.Is(err, external.ErrServerNotFound) {
		t.Fatalf("validate error = %v; want external.ErrServerNotFound without ENDMIN_ALLOW_PROJECT_MCP=1", err)
	}
	if out != "" {
		t.Fatalf("stdout = %q for rejected manifest; want no valid line", out)
	}
}

func TestWorkflowValidateUsesProjectMCPConfigWhenAllowed(t *testing.T) {
	project, path := writeProjectMCPManifest(t)
	t.Chdir(project)
	t.Setenv("ENDMIN_ALLOW_PROJECT_MCP", "1")
	out, err := captureWorkflowStdout(t, func() error {
		return Workflow([]string{"validate", "--agent-dir", t.TempDir(), path})
	})
	if err != nil {
		t.Fatalf("validate rejected project MCP tool with ENDMIN_ALLOW_PROJECT_MCP=1: %v", err)
	}
	if want := "valid: " + path + " (steps needing approval: work)\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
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
	got, err := AgentDir("")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("AgentDir() = %q, want %q", got, want)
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
	got, err = AgentDir(flagDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != flagDir {
		t.Fatalf("AgentDir(%q) = %q", flagDir, got)
	}
}
