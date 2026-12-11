package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestBridgeToolSurface(t *testing.T) {
	f := newFixture(t, nil)
	want := BridgeToolNames()
	for _, name := range WorkspaceToolNames {
		if !slices.Contains(want, name) {
			t.Fatalf("bridge tools %v lack the workspace tool %q", want, name)
		}
	}
	for _, name := range endmin.ExposedToolNames() {
		if !slices.Contains(want, name) {
			t.Fatalf("bridge tools %v lack the engine tool %q", want, name)
		}
	}
	if got := AgentSpec().Tools; !slices.Equal(got, want) {
		t.Fatalf("agent spec tools = %v, want %v", got, want)
	}
	handler := &bridgeHandler{host: f.host}
	names := func() []string {
		out := make([]string, 0, len(want))
		for _, tool := range handler.Tools() {
			out = append(out, tool.Name)
		}
		return out
	}
	wantList := slices.DeleteFunc(slices.Clone(want), func(name string) bool {
		return name == endmin.ToolWorkflowKnowledgeSearch
	})
	if got := names(); !slices.Equal(got, wantList) {
		t.Fatalf("tools/list = %v, want %v", got, wantList)
	}
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName})
	if got := names(); !slices.Equal(got, wantList) {
		t.Fatalf("tools/list in a strict stage = %v, want %v", got, wantList)
	}
	rendered, err := agyagent.Render(AgentSpec())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range want {
		if !strings.Contains(string(rendered), "      "+name+": {eager: true}\n") {
			t.Fatalf("agent.md does not list %q as eager:\n%s", name, rendered)
		}
	}
	if !strings.Contains(string(rendered), "tools: []\n") {
		t.Fatalf("agent.md keeps native tools:\n%s", rendered)
	}
}

func TestBridgeToolNameRecognition(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"removed workspace prefix", "mcp_workflow_read", "", false},
		{"removed legacy prefix", "mcp_workflow_grep", "", false},
		{"typed read prefix", "mcp_workflow_read_file", llm.ReadFileToolName, true},
		{"typed edit prefix", "mcp__workflow__edit_file", llm.EditFileToolName, true},
		{"typed grep prefix", "workflow_grep_search", llm.GrepSearchToolName, true},
		{"workspace bash", "mcp_workflow_bash", llm.BashToolName, true},
		{"native read", llm.ReadToolName, "", false},
		{"native bash", llm.BashToolName, "", false},
		{"native read_file", llm.ReadFileToolName, "", false},
		{"engine tool", "workflow_read", "workflow_read", true},
		{"engine prefix", "mcp_workflow_workflow_read", "workflow_read", true},
		{"engine double prefix", "mcp__workflow__workflow_handoff", "workflow_handoff", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := bridgeToolName(tc.in)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("bridgeToolName(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestWorkspaceBridgeTools(t *testing.T) {
	extra := t.TempDir()
	if err := os.WriteFile(filepath.Join(extra, "add.txt"), []byte("add-dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(opts *Options) { opts.AddDirs = []string{extra} })
	host := f.host
	cwd := host.Cwd()
	if err := os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}
	if text, isErr := call(llm.ReadFileToolName, map[string]any{"path": "main.go"}); isErr || !strings.Contains(text, "package main") {
		t.Fatalf("read_file main.go = %q (error %v)", text, isErr)
	}
	if result, err := callBridgeTool(t, host, llm.ReadToolName, map[string]any{"path": "main.go"}); err != nil || !result.IsError || !strings.Contains(result.Text, ErrUnknownTool.Error()) {
		t.Fatalf("legacy read = %+v (error %v), want an unknown tool", result, err)
	}
	if text, isErr := call(llm.GrepSearchToolName, map[string]any{"pattern": "package", "path": "."}); isErr || !strings.Contains(text, "main.go:1:") {
		t.Fatalf("grep_search main.go = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.GlobFilesToolName, map[string]any{"pattern": "*.go"}); isErr || !strings.Contains(text, "main.go") {
		t.Fatalf("glob_files main.go = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.ReadFileToolName, map[string]any{"path": filepath.Join(extra, "add.txt")}); isErr || !strings.Contains(text, "add-dir") {
		t.Fatalf("read in an add dir = %q (error %v)", text, isErr)
	}
	rel, err := filepath.Rel(cwd, filepath.Join(extra, "add.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(llm.ReadFileToolName, map[string]any{"path": rel}); isErr || !strings.Contains(text, "add-dir") {
		t.Fatalf("read through a relative add-dir path = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.ListToolName, map[string]any{"path": "."}); isErr || !strings.Contains(text, "main.go") {
		t.Fatalf("ls = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.ReadFileToolName, map[string]any{"path": "../outside.txt"}); !isErr || !strings.Contains(text, llm.ErrPathEscape.Error()) {
		t.Fatalf("read escaping the workspace = %q (error %v)", text, isErr)
	}
	storePath := filepath.Join(host.opts.AgentDir, "workflow-store.db")
	if text, isErr := call(llm.ReadFileToolName, map[string]any{"path": storePath}); !isErr || !strings.Contains(text, ErrAgentDirPath.Error()) || !strings.Contains(text, "workflow_read") {
		t.Fatalf("read inside the agent dir = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.WriteToolName, map[string]any{"path": "written.txt", "content": "hi"}); isErr {
		t.Fatalf("write outside a live stage = %q (error %v)", text, isErr)
	}
	data, err := os.ReadFile(filepath.Join(cwd, "written.txt"))
	if err != nil || string(data) != "hi" {
		t.Fatalf("written file = %q, %v", data, err)
	}
}

func TestWorkspaceBridgeStageGating(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.setEntries(stageEntries(endmin.StageResearch))
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}
	if text, isErr := call(llm.WriteToolName, map[string]any{"path": "main.go", "content": "x"}); !isErr || !strings.Contains(text, ErrPolicyReject.Error()) {
		t.Fatalf("write in research = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.EditFileToolName, map[string]any{"path": "main.go", "old": "a", "new": "b"}); !isErr || !strings.Contains(text, ErrPolicyReject.Error()) {
		t.Fatalf("edit in research = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.BashToolName, map[string]any{"command": "true"}); !isErr || !strings.Contains(text, ErrPolicyReject.Error()) {
		t.Fatalf("bash in research = %q (error %v)", text, isErr)
	}
	host.setEntries(stageEntries(endmin.StageExecute))
	if text, isErr := call(llm.BashToolName, map[string]any{"command": "printf bridge"}); isErr || !strings.Contains(text, "bridge") {
		t.Fatalf("bash in execute = %q (error %v)", text, isErr)
	}
	if text, isErr := call(llm.WriteToolName, map[string]any{"path": "main.go", "content": "x"}); isErr {
		t.Fatalf("write in execute = %q (error %v)", text, isErr)
	}
}

func callBridgeTool(t *testing.T, host *Host, tool string, args map[string]any) (acptest.BridgeResult, error) {
	t.Helper()
	return acptest.CallBridge(t.Context(), host.bridge.path, host.bridge.token, tool, args)
}

func TestBridgeShellGuardMode(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		isErr  bool
		output string
	}{
		{"strict", modelconfig.GateStrict, true, ""},
		{"warn", modelconfig.GateWarn, false, "package main"},
		{"off", modelconfig.GateOff, false, "package main"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(opts *Options) {
				opts.Models = modelconfig.Config{ShellGuard: &modelconfig.ShellGuard{Mode: tc.mode}}
			})
			if err := os.WriteFile(filepath.Join(f.host.Cwd(), "main.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			result, err := callBridgeTool(t, f.host, llm.BashToolName, map[string]any{"command": "cat main.go"})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tc.isErr {
				t.Fatalf("bash error = %v, text = %q", result.IsError, result.Text)
			}
			if tc.isErr && !strings.Contains(result.Text, "[shell-guard]") {
				t.Fatalf("bash error text = %q", result.Text)
			}
			if !tc.isErr && !strings.Contains(result.Text, tc.output) {
				t.Fatalf("bash text = %q, want %q", result.Text, tc.output)
			}
		})
	}
}

func TestWorkspaceBridgeRelativePathsResolveAgainstCwd(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "a", "proj")
	lib := filepath.Join(base, "lib")
	for _, dir := range []string{cwd, lib} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(lib, "f.txt"), []byte("sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(opts *Options) {
		opts.Cwd = cwd
		opts.AddDirs = []string{lib}
	})
	result, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": filepath.Join("..", "..", "lib", "f.txt")})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "sibling") {
		t.Fatalf("read through a relative sibling add-dir path = %q (error %v)", result.Text, result.IsError)
	}
	if result, err := callBridgeTool(t, f.host, llm.ListToolName, map[string]any{"path": filepath.Join("..", "..", "lib")}); err != nil {
		t.Fatal(err)
	} else if result.IsError || !strings.Contains(result.Text, "f.txt") {
		t.Fatalf("ls through a relative sibling add-dir path = %q (error %v)", result.Text, result.IsError)
	}
}

func TestNewRequiresCwdWorkspaceWithAgentProfile(t *testing.T) {
	fakeHost := acptest.NewHost()
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	opts := Options{
		AgentDir:     t.TempDir(),
		Cwd:          filepath.Join(t.TempDir(), "missing"),
		AgentProfile: &agyagent.Profile{Name: agyagent.AgentName},
	}
	if _, err := New(context.Background(), rt, opts); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("New error = %v, want ErrNoWorkspace", err)
	}
}
