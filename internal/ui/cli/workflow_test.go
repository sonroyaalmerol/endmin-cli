package cli

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	path := writeManifest(t, project, "flow.workflow.yaml", plainWorkflow("mcp-flow", "'mcp:project-srv:run'"))
	return project, path
}

// plainWorkflow is a workflow without stages that lists tools.
func plainWorkflow(name, tools string) string {
	return "document:\n  dsl: 2.0.0\n  name: " + name + "\n  summary: Checks a change.\nprompt: Check the change.\ntools: [" + tools + "]\n"
}

func validate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return captureWorkflowStdout(t, func() error { return Workflow(append([]string{"validate"}, args...)) })
}

func TestWorkflowValidateAcceptsYAMLAndJSONManifests(t *testing.T) {
	dir := t.TempDir()
	yamlPath := writeManifest(t, dir, "release.workflow.yaml", plainWorkflow("release-check", "read_file"))
	jsonPath := writeManifest(t, dir, "json.workflow.json", `{"document":{"dsl":"2.0.0","name":"json-flow","summary":"Checks a change."},"prompt":"Check the change.","tools":["read_file"]}`)
	out, err := validate(t, yamlPath, jsonPath)
	if err != nil {
		t.Fatalf("validate rejected valid manifests: %v", err)
	}
	if want := "valid: " + yamlPath + "\nvalid: " + jsonPath + "\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

func TestWorkflowValidateReportsEveryFailure(t *testing.T) {
	dir := t.TempDir()
	good := writeManifest(t, dir, "good.workflow.yaml", plainWorkflow("good-flow", "read_file"))
	bad := map[string]string{
		writeManifest(t, dir, "yaml.workflow.yaml", "document: [\n"):                          "yaml",
		writeManifest(t, dir, "tool.workflow.yaml", plainWorkflow("tool-flow", "not_a_tool")): "not_a_tool",
		writeManifest(t, dir, "name.workflow.yaml", plainWorkflow("Bad-Name", "read_file")):   "lowercase",
		writeManifest(t, dir, "reserved.workflow.yaml", plainWorkflow("coding", "read_file")): "built-in",
		writeManifest(t, dir, "empty.workflow.yaml", plainWorkflow("empty-flow", "")):         "neither stages nor tools",
		filepath.Join(dir, "absent.workflow.yaml"):                                            "absent.workflow.yaml",
	}
	out, err := validate(t, append(slices.Collect(maps.Keys(bad)), good)...)
	if err == nil {
		t.Fatal("validate accepted invalid manifests")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want one for the missing file", err)
	}
	if want := "valid: " + good + "\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	for path, want := range bad {
		lines := strings.Split(err.Error(), "\n")
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, path+": ") }) || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %s with %q", err, path, want)
		}
	}
}

func TestWorkflowValidateNeedsAFile(t *testing.T) {
	if _, err := validate(t); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("error = %v, want the usage", err)
	}
}

func TestWorkflowValidateChecksToolsAgainstTheMCPConfig(t *testing.T) {
	agentDir := t.TempDir()
	writeManifest(t, agentDir, "mcp.yaml", "mcpServers:\n  github:\n    command: github-mcp\n    allow_tools: [list_issues]\n  docs:\n    command: docs-mcp\n")
	for tool, want := range map[string]error{
		"mcp:github:list_issues":  nil,
		"mcp:docs:search":         nil,
		"mcp:github:create_issue": external.ErrToolNotAllowed,
		"mcp:missing:list_issues": external.ErrServerNotFound,
	} {
		path := writeManifest(t, t.TempDir(), "flow.workflow.yaml", plainWorkflow("mcp-flow", "'"+tool+"'"))
		if _, err := validate(t, "--agent-dir", agentDir, path); !errors.Is(err, want) {
			t.Errorf("%s: error = %v, want %v", tool, err, want)
		}
	}
}

func TestWorkflowValidateUsesProjectMCPConfigOnlyWhenAllowed(t *testing.T) {
	project, path := writeProjectMCPManifest(t)
	t.Chdir(project)
	for allow, want := range map[string]error{"": external.ErrServerNotFound, "1": nil} {
		t.Setenv("ENDMIN_ALLOW_PROJECT_MCP", allow)
		if _, err := validate(t, "--agent-dir", t.TempDir(), path); !errors.Is(err, want) {
			t.Errorf("ENDMIN_ALLOW_PROJECT_MCP=%q: error = %v, want %v", allow, err, want)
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
