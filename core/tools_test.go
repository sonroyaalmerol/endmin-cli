package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

type widgetLog struct {
	mu      sync.Mutex
	widgets []uiWidget
}

func (l *widgetLog) sink(event HostEvent) {
	if event.Type != EventUIWidget {
		return
	}
	widget, ok := event.Data.(uiWidget)
	if !ok {
		return
	}
	l.mu.Lock()
	l.widgets = append(l.widgets, widget)
	l.mu.Unlock()
}

func (l *widgetLog) last(t *testing.T) uiWidget {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.widgets) == 0 {
		t.Fatal("no ui widget")
	}
	return l.widgets[len(l.widgets)-1]
}

type uiLog struct {
	mu    sync.Mutex
	host  *Host
	kinds []string
	err   error
}

func (l *uiLog) sink(event HostEvent) {
	if event.Type != EventUIRequest {
		return
	}
	request, ok := event.Data.(uiRequest)
	if !ok {
		return
	}
	l.mu.Lock()
	l.kinds = append(l.kinds, request.Kind)
	l.mu.Unlock()
	if err := l.host.RespondUI(request.RequestID, "B", true); err != nil {
		l.mu.Lock()
		l.err = err
		l.mu.Unlock()
	}
}

func (l *uiLog) entries(t *testing.T) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		t.Fatal(l.err)
	}
	return append([]string(nil), l.kinds...)
}

func TestAskUserRoundTrip(t *testing.T) {
	log := &uiLog{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.UITimeout = 2 * time.Second
		opts.Events = log.sink
	})
	log.host = f.host
	result, err := callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": "pick one", "options": []string{"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || result.Text != "B" {
		t.Fatalf("select answer = %q (error %v)", result.Text, result.IsError)
	}
	result, err = callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": "say something"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || result.Text != "B" {
		t.Fatalf("editor answer = %q (error %v)", result.Text, result.IsError)
	}
	kinds := log.entries(t)
	if len(kinds) != 2 || kinds[0] != "select" || kinds[1] != "editor" {
		t.Fatalf("ui kinds = %v, want select then editor", kinds)
	}
}

func TestAskUserWithoutUI(t *testing.T) {
	f := newFixture(t, nil)
	result, err := callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": "anyone?"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "no operator UI") {
		t.Fatalf("answer = %q (error %v)", result.Text, result.IsError)
	}
}

func TestAskUserTimeout(t *testing.T) {
	var events eventLog
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.UITimeout = 20 * time.Millisecond
		opts.Events = events.sink
	})
	result, err := callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": "anyone?"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "no answer") {
		t.Fatalf("answer = %q (error %v)", result.Text, result.IsError)
	}
	if events.count(EventUIRequest) != 1 {
		t.Fatalf("ui requests = %d, want 1", events.count(EventUIRequest))
	}
}

func TestAskUserCancelled(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := newBridgeHandler(f.host).Call(ctx, AskUserToolName, []byte(`{"question":"anyone?"}`), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if result.Text != "" || result.IsError {
		t.Fatalf("result = %+v, want empty", result)
	}
}

func TestTodoWidget(t *testing.T) {
	log := &widgetLog{}
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	call := func(items any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, f.host, TodoToolName, map[string]any{"items": items})
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}
	text, isErr := call([]map[string]any{
		{"title": "one", "status": "pending"},
		{"title": "two", "status": "in_progress"},
		{"title": "three", "status": "done"},
	})
	if isErr || text != "[ ] one\n[~] two\n[x] three" {
		t.Fatalf("todo text = %q (error %v)", text, isErr)
	}
	widget := log.last(t)
	if widget.Key != TodoToolName || !slices.Equal(widget.Lines, []string{"[ ] one", "[~] two", "[x] three"}) {
		t.Fatalf("widget = %+v", widget)
	}
	text, isErr = call([]map[string]any{{"title": "only", "status": "done"}})
	if isErr || text != "[x] only" {
		t.Fatalf("replaced todo text = %q (error %v)", text, isErr)
	}
	if widget = log.last(t); widget.Key != TodoToolName || !slices.Equal(widget.Lines, []string{"[x] only"}) {
		t.Fatalf("replaced widget = %+v", widget)
	}
	text, isErr = call([]map[string]any{})
	if isErr || text != "todo list cleared" {
		t.Fatalf("cleared todo text = %q (error %v)", text, isErr)
	}
	if widget = log.last(t); widget.Key != TodoToolName || len(widget.Lines) != 0 {
		t.Fatalf("cleared widget = %+v", widget)
	}
	text, isErr = call([]map[string]any{{"title": "bad", "status": "blocked"}})
	if !isErr || !strings.Contains(text, "unknown status") {
		t.Fatalf("bad status text = %q (error %v)", text, isErr)
	}
}

func newWebFixture(t *testing.T) (*hostFixture, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			_, _ = fmt.Fprint(w, `<a class="result__a" href="https://ddg.test/">DDG</a><a class="result__snippet">ddg hit</a>`)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<html><body><p>Page body</p></body></html>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := toolloop.NewWebClient()
	client.DDGURL = server.URL + "/search"
	client.Env = func(string) string { return "" }
	f := newFixture(t, func(opts *Options) { opts.Web = client })
	return f, server
}

func TestWebToolsStageGating(t *testing.T) {
	f, _ := newWebFixture(t)
	result, err := callBridgeTool(t, f.host, toolloop.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, ErrInactiveTool.Error()) {
		t.Fatalf("inactive search = %q (error %v)", result.Text, result.IsError)
	}
}

func TestWebToolsRunWhenActive(t *testing.T) {
	f, server := newWebFixture(t)
	f.host.SetActive(append(f.host.Active(), toolloop.WebSearchToolName, toolloop.WebFetchToolName))
	result, err := callBridgeTool(t, f.host, toolloop.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "https://ddg.test/") {
		t.Fatalf("search = %q (error %v)", result.Text, result.IsError)
	}
	result, err = callBridgeTool(t, f.host, toolloop.WebFetchToolName, map[string]any{"url": server.URL + "/page"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "Page body") {
		t.Fatalf("fetch = %q (error %v)", result.Text, result.IsError)
	}
}

// Asking the user works in every stage, Research included.
func TestPassthroughToolsPassTheStageGate(t *testing.T) {
	f, _ := newWebFixture(t)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	result, err := callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": "continue?"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.Text, workflow.ErrPreExecuteToolBlocked) || !strings.Contains(result.Text, "no operator UI") {
		t.Fatalf("ask_user in research = %q (error %v)", result.Text, result.IsError)
	}
}

func TestBridgeToolSurface(t *testing.T) {
	f := newFixture(t, nil)
	want := BridgeToolNames()
	for _, name := range WorkspaceToolNames {
		if !slices.Contains(want, name) {
			t.Fatalf("bridge tools %v lack the workspace tool %q", want, name)
		}
	}
	for _, name := range coding.ExposedToolNames() {
		if !slices.Contains(want, name) {
			t.Fatalf("bridge tools %v lack the engine tool %q", want, name)
		}
	}
	handler := newBridgeHandler(f.host)
	names := func() []string {
		out := make([]string, 0, len(want))
		for _, tool := range handler.Tools() {
			out = append(out, tool.Name)
		}
		return out
	}
	// A coding session lists the coding tools and those it borrows, not
	// the rest of other types'.
	codingType, err := LookupType("coding")
	if err != nil {
		t.Fatal(err)
	}
	wantList := slices.DeleteFunc(slices.Clone(want), func(name string) bool {
		return !slices.Contains(codingType.Tools, name) && slices.ContainsFunc(Types(), func(t adapter.Type) bool { return slices.Contains(t.Tools, name) })
	})
	if got := names(); !slices.Equal(got, wantList) {
		t.Fatalf("tools/list = %v, want %v", got, wantList)
	}
	f.host.setEntries(stageEntries(workflow.StageResearch))
	f.host.SetActive([]string{toolloop.ReadToolName})
	if got := names(); !slices.Equal(got, wantList) {
		t.Fatalf("tools/list in a strict stage = %v, want %v", got, wantList)
	}
	rendered, err := agent.RenderAgyAgent(AgentSpec())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rendered), "mcpServers:") {
		t.Fatalf("static server duplicates the session bridge: %s", rendered)
	}
	if !strings.Contains(string(rendered), "tools: []\n") {
		t.Fatalf("agent.md keeps native tools:\n%s", rendered)
	}
}

func TestAgentSpecDescribesWorkflowMCPServer(t *testing.T) {
	body := AgentSpec().Body.String()
	for _, want := range []string{"workflow MCP", "call_mcp_tool", "## Tool arguments"} {
		if !strings.Contains(body, want) {
			t.Fatalf("agent body lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "run_command") || strings.Contains(body, "## Overrides") {
		t.Fatalf("agent body repeats native instructions: %s", body)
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
	if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": "main.go"}); isErr || !strings.Contains(text, "package main") {
		t.Fatalf("read_file main.go = %q (error %v)", text, isErr)
	}
	if result, err := callBridgeTool(t, host, toolloop.ReadToolName, map[string]any{"path": "main.go"}); err != nil || !result.IsError || !strings.Contains(result.Text, ErrUnknownTool.Error()) {
		t.Fatalf("legacy read = %+v (error %v), want an unknown tool", result, err)
	}
	if text, isErr := call(toolloop.GrepSearchToolName, map[string]any{"pattern": "package", "path": "."}); isErr || !strings.Contains(text, "main.go:1:") {
		t.Fatalf("grep_search main.go = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.GlobFilesToolName, map[string]any{"pattern": "*.go"}); isErr || !strings.Contains(text, "main.go") {
		t.Fatalf("glob_files main.go = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": filepath.Join(extra, "add.txt")}); isErr || !strings.Contains(text, "add-dir") {
		t.Fatalf("read in an add dir = %q (error %v)", text, isErr)
	}
	rel, err := filepath.Rel(cwd, filepath.Join(extra, "add.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": rel}); isErr || !strings.Contains(text, "add-dir") {
		t.Fatalf("read through a relative add-dir path = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.ListToolName, map[string]any{"path": "."}); isErr || !strings.Contains(text, "main.go") {
		t.Fatalf("ls = %q (error %v)", text, isErr)
	}
	// Before a run the model may look outside the workspace, as in Research;
	// once a run is past Research it works from what Research found.
	host.setEntries(stageEntries(workflow.StagePlan))
	if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": "../outside.txt"}); !isErr || !strings.Contains(text, toolloop.ErrPathEscape.Error()) {
		t.Fatalf("read escaping the workspace = %q (error %v)", text, isErr)
	}
	host.setEntries(nil)
	pathArgs := map[string]any{"path": filepath.Join(host.opts.AgentDir, "workflows", "workflow-store.db")}
	if text, isErr := call(toolloop.ReadFileToolName, pathArgs); !isErr || !strings.Contains(text, ErrAgentDirPath.Error()) {
		t.Fatalf("read inside the workflow dir = %q (error %v)", text, isErr)
	}
	pathArgs["path"] = filepath.Join(host.opts.AgentDir, "runs", "run.json")
	if text, isErr := call(toolloop.ReadFileToolName, pathArgs); !isErr || !strings.Contains(text, ErrAgentDirPath.Error()) {
		t.Fatalf("read inside the agent dir outside workflows = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.WriteToolName, map[string]any{"path": "written.txt", "content": "hi"}); isErr {
		t.Fatalf("write outside a live stage = %q (error %v)", text, isErr)
	}
	data, err := os.ReadFile(filepath.Join(cwd, "written.txt"))
	if err != nil || string(data) != "hi" {
		t.Fatalf("written file = %q, %v", data, err)
	}
}

func TestAListOfEditsReachesAnAddDirWithoutAsking(t *testing.T) {
	extra := t.TempDir()
	f := newFixture(t, func(opts *Options) { opts.AddDirs = []string{extra} })
	asked := denyOutside(f.host)
	inCwd, inExtra := filepath.Join(f.host.Cwd(), "a.txt"), filepath.Join(extra, "b.txt")
	for _, path := range []string{inCwd, inExtra} {
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := callBridgeTool(t, f.host, toolloop.EditFileToolName, map[string]any{"edits": []any{
		map[string]any{"path": "a.txt", "old": "old", "new": "new"},
		map[string]any{"path": inExtra, "old": "old", "new": "new"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "wrote 2 file(s)") || len(*asked) != 0 {
		t.Fatalf("result = %+v, asked %q, want both files written and nobody asked", result, *asked)
	}
	for _, path := range []string{inCwd, inExtra} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "new\n" {
			t.Errorf("%s = %q, %v, want the edit", path, data, err)
		}
	}
}

func TestAListOfEditsWithOneRefusedPathWritesNothing(t *testing.T) {
	f := newFixture(t, nil)
	denyOutside(f.host)
	inCwd := filepath.Join(f.host.Cwd(), "a.txt")
	outside := filepath.Join(t.TempDir(), "b.txt")
	inAgentDir := filepath.Join(f.host.opts.AgentDir, "b.txt")
	for _, path := range []string{inCwd, outside, inAgentDir} {
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]error{outside: toolloop.ErrPathEscape, inAgentDir: ErrAgentDirPath} {
		result, err := callBridgeTool(t, f.host, toolloop.EditFileToolName, map[string]any{"edits": []any{
			map[string]any{"path": "a.txt", "old": "old", "new": "new"},
			map[string]any{"path": path, "old": "old", "new": "new"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(result.Text, want.Error()) {
			t.Errorf("result with %s = %+v, want %v", path, result, want)
		}
		for _, kept := range []string{inCwd, path} {
			if data, err := os.ReadFile(kept); err != nil || string(data) != "old\n" {
				t.Errorf("%s = %q, %v, want it untouched", kept, data, err)
			}
		}
	}
}

func TestBridgeServesWaitUntil(t *testing.T) {
	f := newFixture(t, nil)
	var names []string
	for _, tool := range newBridgeHandler(f.host).Tools() {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, toolloop.WaitUntilToolName) {
		t.Fatalf("bridge tools = %v, want %s", names, toolloop.WaitUntilToolName)
	}
}

func TestWorkspaceBridgeStageGating(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	inRun(t, host, workflow.StageResearch)
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}
	if text, isErr := call(toolloop.WriteToolName, map[string]any{"path": "main.go", "content": "x"}); !isErr || !strings.Contains(text, workflow.ErrPreExecuteToolBlocked) {
		t.Fatalf("write in research = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.EditFileToolName, map[string]any{"path": "main.go", "old": "a", "new": "b"}); !isErr || !strings.Contains(text, workflow.ErrPreExecuteToolBlocked) {
		t.Fatalf("edit in research = %q (error %v)", text, isErr)
	}
	if text, isErr := call(toolloop.RunProgramToolName, map[string]any{"argv": []string{"true"}}); !isErr || !strings.Contains(text, workflow.ErrPreExecuteToolBlocked) {
		t.Fatalf("run_program in research = %q (error %v)", text, isErr)
	}
	inRun(t, host, workflow.StageExecute)
	if text, isErr := call(toolloop.RunProgramToolName, map[string]any{"argv": []string{"printf", "bridge"}}); isErr || !strings.Contains(text, "bridge") {
		t.Fatalf("run_program in execute = %q (error %v)", text, isErr)
	}
	// The primary model writes the run's notes; workers write the code.
	if text, isErr := call(toolloop.WriteToolName, map[string]any{"path": "main.go", "content": "x"}); !isErr || !strings.Contains(text, workflow.ErrExecuteDirectWrite) {
		t.Fatalf("write in execute = %q (error %v)", text, isErr)
	}
}

func TestProgramsRunInAnAddDirNamedByCwdWithoutAsking(t *testing.T) {
	extra := t.TempDir()
	f := newFixture(t, func(opts *Options) { opts.AddDirs = []string{extra} })
	asked := denyOutside(f.host)
	relative, err := filepath.Rel(f.host.Cwd(), extra)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{toolloop.RunProgramToolName, map[string]any{"argv": []string{"pwd"}, "cwd": extra}},
		{toolloop.RunProgramToolName, map[string]any{"argv": []string{"pwd"}, "cwd": relative}},
		{toolloop.BackgroundToolName, map[string]any{"action": "start", "argv": []string{"pwd"}, "cwd": extra, "until": "never printed"}},
	} {
		result, err := callBridgeTool(t, f.host, call.tool, call.args)
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError || !strings.Contains(result.Text, filepath.Base(extra)) {
			t.Errorf("%s with %v = %q (error %v), want it to run in the add dir", call.tool, call.args, result.Text, result.IsError)
		}
	}
	if len(*asked) > 0 {
		t.Errorf("asked about %q, want an add dir to need no approval", *asked)
	}
}

func callBridgeTool(t *testing.T, host *Host, tool string, args map[string]any) (testkit.BridgeResult, error) {
	t.Helper()
	return testkit.CallBridge(t.Context(), host.bridge.Path, host.bridge.Token, tool, args)
}

func TestBridgeShellGuardMode(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		isErr  bool
		output string
	}{
		{"strict", spec.GateStrict, true, ""},
		{"warn", spec.GateWarn, false, "package main"},
		{"off", spec.GateOff, false, "package main"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(opts *Options) {
				opts.Models = spec.ModelConfig{ShellGuard: &spec.ShellGuard{Mode: tc.mode}}
			})
			if err := os.WriteFile(filepath.Join(f.host.Cwd(), "main.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			result, err := callBridgeTool(t, f.host, toolloop.RunProgramToolName, map[string]any{"argv": []string{"cat", "main.go"}})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tc.isErr {
				t.Fatalf("run_program error = %v, text = %q", result.IsError, result.Text)
			}
			if tc.isErr && !strings.Contains(result.Text, "[shell-guard]") {
				t.Fatalf("run_program error text = %q", result.Text)
			}
			if !tc.isErr && !strings.Contains(result.Text, tc.output) {
				t.Fatalf("run_program text = %q, want %q", result.Text, tc.output)
			}
		})
	}
}

func TestNewRequiresCwdWorkspaceWithAgentProfile(t *testing.T) {
	fakeHost := testkit.NewACPHost()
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
		AgentProfile: &agent.AgyProfile{Name: agent.AgyAgentName},
	}
	if _, err := NewHost(context.Background(), rt, opts); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("New error = %v, want ErrNoWorkspace", err)
	}
}

func TestOpsDoesNotOfferToolsItRefuses(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.WorkflowType = ops.Name })
	handler := newBridgeHandler(f.host)
	var names []string
	for _, tool := range handler.Tools() {
		names = append(names, tool.Name)
	}
	for _, name := range WorkspaceToolNames {
		if name != toolloop.RunScriptToolName && slices.Contains(names, name) {
			t.Errorf("ops offers %s, which it refuses", name)
		}
	}
	for _, name := range []string{"ops_exec", "secret_request", AskUserToolName, toolloop.RunScriptToolName} {
		if !slices.Contains(names, name) {
			t.Errorf("ops does not offer %s; it has %v", name, names)
		}
	}
}

// Design asks what shapes it, at most its budget, and never twice.
func TestDesignAsksEachQuestionOnceAndNotTooMany(t *testing.T) {
	log := &uiLog{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.UITimeout = 2 * time.Second
		opts.Events = log.sink
	})
	log.host = f.host
	f.host.setEntries(stageEntries(workflow.StageDesign))
	ask := func(question string) string {
		t.Helper()
		result, err := callBridgeTool(t, f.host, AskUserToolName, map[string]any{"question": question, "options": []string{"A (recommended)", "B"}})
		if err != nil || result.IsError {
			t.Fatalf("%q: %v %s", question, err, result.Text)
		}
		return result.Text
	}
	if got := ask("Which store keeps the sessions?"); got != "B"+recordDecision {
		t.Fatalf("answer = %q", got)
	}
	if got := ask("  which store keeps the sessions "); !strings.Contains(got, "earlier in this run: B") {
		t.Fatalf("asked again: %q", got)
	}
	budget := workflow.QuestionBudget(workflow.StageDesign)
	for i := 1; i < budget; i++ {
		ask(fmt.Sprintf("Question %d?", i))
	}
	if got := ask("One more?"); !strings.Contains(got, "Decide the rest yourself") {
		t.Fatalf("the budget was exceeded: %q", got)
	}
	if n := len(log.entries(t)); n != budget {
		t.Fatalf("the user was asked %d times, want %d", n, budget)
	}
	// Another stage of the run has its own, and keeps what was answered.
	f.host.setEntries(stageEntries(workflow.StagePlan))
	if got := ask("Question 1?"); !strings.Contains(got, "earlier in this run") {
		t.Fatalf("plan asked again: %q", got)
	}
	if got := ask("Something new?"); got != "B" {
		t.Fatalf("plan: %q", got)
	}
}

// In Execute the implementer changes the project: what the model's own
// command changed goes back, whatever the command, and the model is told.
func TestACommandOfTheModelInExecuteChangesNothing(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	file := filepath.Join(host.Cwd(), "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host.Cwd(), "change.sh"), []byte("printf 'package other\\n' > main.go && printf x > new.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inRun(t, host, workflow.StageExecute)
	result, err := callBridgeTool(t, host, toolloop.RunProgramToolName, map[string]any{"argv": []string{"sh", "./change.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, "were put back") || !strings.Contains(result.Text, "main.go") {
		t.Fatalf("result = %q", result.Text)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "package main\n" {
		t.Fatalf("main.go = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(host.Cwd(), "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("a new file stayed: %v", err)
	}
}

func TestBridgeLoadsOnlyTheHotToolsEagerly(t *testing.T) {
	f := newFixture(t, nil)
	var eager []string
	eagerBytes := 0
	for _, tool := range newBridgeHandler(f.host).Tools() {
		if !tool.Meta.AlwaysLoad {
			continue
		}
		eager = append(eager, tool.Name)
		data, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"_meta":{"antigravity/alwaysLoad":true}`) {
			t.Fatalf("eager tool %s lacks the agy hint: %s", tool.Name, data)
		}
		eagerBytes += len(data)
	}
	slices.Sort(eager)
	want := slices.Sorted(slices.Values(eagerToolNames))
	if !slices.Equal(eager, want) {
		t.Fatalf("eager tools = %v, want %v", eager, want)
	}
	// agy drops eager schemas past its 20,000-token customization budget,
	// which skills and rules share; stay well inside it.
	if eagerBytes > 40_000 {
		t.Fatalf("eager tool schemas take %d bytes, past the budget", eagerBytes)
	}
	t.Logf("eager tool schemas: %d bytes", eagerBytes)
}

func TestFitClipsALargeResultWithoutAnAgyAgent(t *testing.T) {
	f := newFixture(t, nil)
	spill.Use(spill.Dir(t.TempDir()))
	text := strings.Repeat("x", 4*toolloop.MaxToolTextBytes)
	got := f.host.fit(t.Context(), "bench", mcp.Result{Text: text})
	if len(got.Text) > toolloop.MaxToolTextBytes {
		t.Fatalf("fit kept %d bytes for a non-agy session, want at most %d", len(got.Text), toolloop.MaxToolTextBytes)
	}
	_, rest, ok := strings.Cut(got.Text, "is saved at `")
	if !ok {
		t.Fatalf("clipped result lacks the save path: %q", got.Text)
	}
	path, _, _ := strings.Cut(rest, "`")
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != text {
		t.Fatalf("saved text = %d bytes, %v; want the whole %d-byte result", len(saved), err, len(text))
	}
}

func TestFitKeepsAResultAtTheLimitWithoutAnAgyAgent(t *testing.T) {
	f := newFixture(t, nil)
	dir := t.TempDir()
	spill.Use(spill.Dir(dir))
	text := strings.Repeat("x", toolloop.MaxToolTextBytes)
	got := f.host.fit(t.Context(), "bench", mcp.Result{Text: text})
	if got.Text != text {
		t.Fatalf("fit changed a result of %d bytes at the %d-byte limit: got %d bytes", len(text), toolloop.MaxToolTextBytes, len(got.Text))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("fit saved %d spill files for a result at the limit, want none", len(entries))
	}
}

func TestFitHidesAnOversizedUngatedResultBeforeSavingIt(t *testing.T) {
	f, _ := screened(t, nil, hideOne)
	spill.Use(spill.Dir(t.TempDir()))
	secret := strings.Repeat("Ab3-", 497)
	lines := make([]string, 30)
	for i := range lines {
		lines[i] = strings.Repeat("a", 2000)
	}
	lines[17] = "DB_PASSWORD=" + secret
	f.file(t, "big.txt", strings.Join(lines, "\n")+"\n")
	result, err := f.host.toolHandler().Call(t.Context(), toolloop.ReadFileToolName, json.RawMessage(`{"path":"big.txt"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := result.Text
	if strings.Contains(got, "Ab3-") {
		t.Fatal("the clipped reply kept a piece of the secret beyond the cut")
	}
	if !strings.Contains(got, "{{secret:db_password") {
		t.Fatalf("the clipped reply holds no placeholder for the secret it cut: %q", got)
	}
	_, rest, ok := strings.Cut(got, "is saved at `")
	if !ok {
		t.Fatalf("clipped result lacks the save path: %q", got)
	}
	path, _, _ := strings.Cut(rest, "`")
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "Ab3-") {
		t.Fatal("the saved whole text holds the secret in clear")
	}
	if !strings.Contains(string(saved), "{{secret:db_password") {
		t.Fatalf("the saved whole text holds no placeholder for the secret: %d bytes", len(saved))
	}
}

func TestFitPagesALargeResultForAnAgyAgent(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "acp.log")
	if err := os.WriteFile(logFile, []byte("started\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(opts *Options) {
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	})
	f.host.fallbackWait = time.Millisecond
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("x", 4*toolloop.MaxToolTextBytes)
	got := f.host.fit(t.Context(), "bench", mcp.Result{Text: text})
	if !strings.Contains(got.Text, "Part 1 of") || !strings.Contains(got.Text, workflow.ReadMoreTool) {
		t.Fatalf("agy result of %d bytes was not paged into a read_more part", len(got.Text))
	}
}

func specBytes(tools []mcp.Tool) int {
	total := 0
	for _, tool := range tools {
		total += len(tool.Name) + len(tool.Description) + len(tool.InputSchema)
	}
	return total
}

func TestToolSpecBytes(t *testing.T) {
	codingHost := newFixture(t, nil).host
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		tools := codingHost.bridge.ForStage(stage).Tools()
		size := specBytes(tools)
		if len(tools) == 0 || size == 0 {
			t.Fatalf("coding %s offers %d tools in %d bytes", workflow.StageName(stage), len(tools), size)
		}
		t.Logf("coding %s: %d tools, %d bytes", workflow.StageName(stage), len(tools), size)
	}
	roles := map[spec.Role][]string{}
	for _, role := range []spec.Role{spec.Technician, spec.LinuxTechnician, spec.WindowsTechnician, spec.NetworkTechnician, spec.KubernetesTechnician} {
		roles[role] = []string{"antigravity/worker"}
	}
	leadSizes := map[string]int{}
	leadTools := map[string][]mcp.Tool{}
	for _, mode := range []struct {
		name    string
		models  spec.ModelConfig
		staffed bool
	}{
		{"ops lead", spec.ModelConfig{}, false},
		{"ops lead with worker", spec.ModelConfig{Roles: roles}, true},
	} {
		host := newFixture(t, func(opts *Options) {
			opts.WorkflowType = ops.Name
			opts.Models = mode.models
		}).host
		tools := host.bridge.ForStage(-1).Tools()
		hasWorker := slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Name == ops.WorkerName })
		if hasWorker != mode.staffed {
			t.Fatalf("%s offers %s: %v, want %v", mode.name, ops.WorkerName, hasWorker, mode.staffed)
		}
		size := specBytes(tools)
		if len(tools) == 0 || size == 0 {
			t.Fatalf("%s offers %d tools in %d bytes", mode.name, len(tools), size)
		}
		leadSizes[mode.name] = size
		leadTools[mode.name] = tools
		t.Logf("%s: %d tools, %d bytes", mode.name, len(tools), size)
	}
	if leadSizes["ops lead with worker"] >= leadSizes["ops lead"] {
		t.Fatalf("staffed ops lead offers %d bytes, want fewer than the unstaffed %d", leadSizes["ops lead with worker"], leadSizes["ops lead"])
	}
	var workerLoop *toolloop.Loop
	var workerTools []mcp.Tool
	var serveErr, closeErr error
	executeOpsWorker(t, newFixture(t, opsLead).host.guide.Guide, func(ctx context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
		workerLoop = loop
		server, err := loop.Serve()
		if err != nil {
			serveErr = err
			return spec.StageOutput{}, err
		}
		tools := toolloop.WithWaiting(ctx, server, WaitToolName, defaultCallBudget)
		workerTools = tools.Tools()
		tools.Close()
		closeErr = server.Close()
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	})
	if workerLoop == nil {
		t.Fatal("ops worker ran no loop")
	}
	if serveErr != nil {
		t.Fatal(serveErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	for _, want := range []string{toolloop.SubmitToolName, WaitToolName, guidance.ReadSkillName, toolloop.RunScriptToolName} {
		if !slices.ContainsFunc(workerTools, func(tool mcp.Tool) bool { return tool.Name == want }) {
			t.Fatalf("ops worker offers no %s tool", want)
		}
	}
	size := specBytes(workerTools)
	if len(workerTools) == 0 || size == 0 {
		t.Fatalf("ops worker offers %d tools in %d bytes", len(workerTools), size)
	}
	t.Logf("ops worker: %d tools, %d bytes", len(workerTools), size)
	hidden := append(gitops.Names(), backups.Name, cloudflare.Name)
	requireDeferred(t, "ops lead", leadTools["ops lead"], hidden)
	requireDeferred(t, "ops worker", workerTools, hidden)
}

func requireDeferred(t *testing.T, who string, offered []mcp.Tool, hidden []string) {
	t.Helper()
	byName := map[string]mcp.Tool{}
	for _, tool := range offered {
		byName[tool.Name] = tool
	}
	for _, name := range []string{mcp.LoadToolName, mcp.RunToolName} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("%s is not offered %s, want it to reach the deferred tools", who, name)
		}
	}
	description := byName[mcp.LoadToolName].Description
	_, list, _ := strings.Cut(description, "The tools: ")
	loadable := strings.Split(strings.TrimSuffix(list, "."), ", ")
	for _, name := range hidden {
		if _, ok := byName[name]; ok {
			t.Errorf("%s is offered %s directly, want it deferred so its schema is not sent", who, name)
		}
		if !slices.Contains(loadable, name) {
			t.Errorf("%s cannot load %s, want load_tool to name it: %q", who, name, description)
		}
	}
}

func executeOpsWorker(t *testing.T, guide *guidance.Guide, agentLoop func(context.Context, string, *toolloop.Loop) (spec.StageOutput, error)) {
	t.Helper()
	driver, err := ops.New(adapter.Deps{
		Runner:    &targets.Host{},
		Vault:     targets.NewVault(nil),
		Guide:     guide,
		Models:    spec.ModelConfig{Roles: map[spec.Role][]string{spec.LinuxTechnician: {"antigravity/worker"}, spec.WindowsTechnician: {"antigravity/worker"}}}.Now,
		AgentLoop: agentLoop,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := driver.Execute(t.Context(), ops.WorkerName, "", json.RawMessage(`{"task":"look","targets":["local"]}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("ops worker = %+v, %v", result, err)
	}
}

func opsLead(opts *Options) { opts.WorkflowType = ops.Name }

func logPromptBytes(t *testing.T, mode, text string) {
	t.Helper()
	if text == "" {
		t.Fatalf("%s has an empty system prompt", mode)
	}
	t.Logf("%s: %d prompt bytes, sha256 %x", mode, len(text), sha256.Sum256([]byte(text)))
}

func TestOfferedToolPromptsFollowTheStage(t *testing.T) {
	const guidance = "Delegate workflow discovery to `discover_worker`"
	const implementGuidance = "Delegate Execute-stage code changes to `implement_worker`"
	f := newFixture(t, nil)
	compose := func(stage int) string {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatal(err)
		}
		return lastSystemPrompt(f)
	}
	design := compose(workflow.StageDesign)
	if strings.Contains(design, guidance) {
		t.Fatalf("the design prompt carries the discover_worker guidance, but design does not offer discover_worker")
	}
	plan := compose(workflow.StagePlan)
	if strings.Contains(plan, guidance) {
		t.Fatalf("the plan prompt carries the discover_worker guidance, but plan does not offer discover_worker")
	}
	if strings.Contains(plan, implementGuidance) {
		t.Fatalf("the plan prompt carries the implement_worker guidance, but plan does not offer implement_worker")
	}
	execute := compose(workflow.StageExecute)
	if !strings.Contains(execute, guidance) || !strings.Contains(execute, implementGuidance) {
		t.Fatalf("the execute prompt lacks the discover_worker or implement_worker guidance after a plan session: the offered tools' prompts do not reach the model")
	}
	if again := compose(workflow.StageExecute); again != execute {
		t.Fatalf("the execute prompt changes between sessions, so the prompt cache misses: first %d bytes, second %d bytes", len(execute), len(again))
	}
}

func TestSessionWithoutStagePromptFollowsTheEnabledTools(t *testing.T) {
	const guidance = "Delegate workflow discovery to `discover_worker`"
	f := newFixture(t, nil)
	compose := func(enabled []string) string {
		f.host.SetActive(enabled)
		if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{}); err != nil {
			t.Fatal(err)
		}
		return lastSystemPrompt(f)
	}
	if on := compose([]string{coding.ToolDiscoverWorkerName}); !strings.Contains(on, guidance) {
		t.Fatalf("the prompt lacks the discover_worker guidance although discover_worker is enabled")
	}
	if off := compose(nil); strings.Contains(off, guidance) {
		t.Fatalf("the prompt carries the discover_worker guidance although discover_worker is disabled")
	}
}

func TestBorrowedToolPromptReachesAStage(t *testing.T) {
	const lentPrompt = "Lent tool guidance for the model."
	f := newFixture(t, nil)
	lent := adapter.Lending{Tool: func(adapter.Deps) adapter.Tool {
		return adapter.Tool{Spec: adapter.ToolSpec{Name: "lent", Prompt: prompt.Content(lentPrompt)}}
	}}
	typ := routing.Borrowing(adapter.Type{
		Name:     "plain",
		Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
		New:      func(adapter.Deps) (adapter.Driver, error) { return &strictDriver{}, nil },
	}, []adapter.Lending{lent})
	driver, err := typ.New(adapter.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.host.driver.Swap(typ, typ.Prompt, driver, nil, nil).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageDesign)); err != nil {
		t.Fatal(err)
	}
	if got := lastSystemPrompt(f); strings.Count(got, lentPrompt) != 1 {
		t.Fatalf("the design prompt carries the borrowed tool's prompt %d times, want once: the model is told when to call it; got %q", strings.Count(got, lentPrompt), got)
	}
}

func TestPromptBytes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if got, err := os.UserHomeDir(); err != nil || got != home {
		t.Fatalf("home directory = %q (error %v), want the test home %q, so the prompt bytes do not depend on the machine", got, err, home)
	}
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		f := newFixture(t, nil)
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatal(err)
		}
		logPromptBytes(t, "coding "+workflow.StageName(stage), lastSystemPrompt(f))
	}
	homeHost := newFixture(t, atHome)
	if _, err := homeHost.host.NewSession(t.Context(), spec.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	logPromptBytes(t, "home", lastSystemPrompt(homeHost))
	lead := newFixture(t, opsLead)
	if _, err := lead.host.NewSession(t.Context(), spec.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	logPromptBytes(t, "ops lead", lastSystemPrompt(lead))
	var workerPrompt string
	executeOpsWorker(t, lead.host.guide.Guide, func(_ context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
		workerPrompt = loop.SystemPrompt.String()
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	})
	logPromptBytes(t, "ops worker", workerPrompt)
}
