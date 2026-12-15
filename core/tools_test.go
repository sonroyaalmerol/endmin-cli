package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestPassthroughBridgeSurface(t *testing.T) {
	f := newFixture(t, nil)
	names := BridgeToolNames()
	specs := make(map[string]endmin.MCPTool)
	for _, spec := range (&bridgeHandler{host: f.host}).Tools() {
		specs[spec.Name] = spec
	}
	for _, name := range PassthroughToolNames {
		if !slices.Contains(names, name) {
			t.Fatalf("bridge tools %v lack the passthrough %q", names, name)
		}
		spec, ok := specs[name]
		if !ok {
			t.Fatalf("tools/list lacks the passthrough %q", name)
		}
		if len(spec.InputSchema) == 0 {
			t.Fatalf("passthrough %q has no schema", name)
		}
	}
}

func TestPassthroughAgentSpec(t *testing.T) {
	rendered, err := agent.RenderAgyAgent(AgentSpec())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range PassthroughToolNames {
		if !strings.Contains(string(rendered), "      "+name+": {eager: true}\n") {
			t.Fatalf("agent.md does not list %q as eager:\n%s", name, rendered)
		}
	}
}

func TestPassthroughNamesAreDisjoint(t *testing.T) {
	reserved := append([]string(nil), agyNativeTools...)
	reserved = append(reserved, agyResidualTools...)
	for _, name := range BridgeToolNames() {
		if !slices.Contains(reserved, name) {
			continue
		}
		if workspaceArgKeys(name) == nil {
			t.Fatalf("bridge tool %q collides with an agy native or residual tool", name)
		}
	}
	for _, name := range PassthroughToolNames {
		if slices.Contains(WorkspaceToolNames, name) {
			t.Fatalf("passthrough %q collides with a workspace tool", name)
		}
		if slices.Contains(endmin.ExposedToolNames(), name) {
			t.Fatalf("passthrough %q collides with an engine tool", name)
		}
	}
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
	result, err := (&bridgeHandler{host: f.host}).Call(ctx, AskUserToolName, []byte(`{"question":"anyone?"}`), nil)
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
	client := llm.NewWebClient()
	client.DDGURL = server.URL + "/search"
	client.Env = func(string) string { return "" }
	f := newFixture(t, func(opts *Options) { opts.Web = client })
	return f, server
}

func TestWebToolsStageGating(t *testing.T) {
	f, _ := newWebFixture(t)
	result, err := callBridgeTool(t, f.host, llm.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, ErrInactiveTool.Error()) {
		t.Fatalf("inactive search = %q (error %v)", result.Text, result.IsError)
	}
}

func TestWebToolsRunWhenActive(t *testing.T) {
	f, server := newWebFixture(t)
	f.host.SetActive(append(f.host.Active(), llm.WebSearchToolName, llm.WebFetchToolName))
	result, err := callBridgeTool(t, f.host, llm.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "https://ddg.test/") {
		t.Fatalf("search = %q (error %v)", result.Text, result.IsError)
	}
	result, err = callBridgeTool(t, f.host, llm.WebFetchToolName, map[string]any{"url": server.URL + "/page"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "Page body") {
		t.Fatalf("fetch = %q (error %v)", result.Text, result.IsError)
	}
}

func TestPassthroughHonoursEngineBlock(t *testing.T) {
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
	if !result.IsError || !strings.Contains(result.Text, workflow.ErrPreExecuteToolBlocked) {
		t.Fatalf("blocked ask_user = %q (error %v)", result.Text, result.IsError)
	}
}

func TestPrefixedPassthroughCallsAreAllowed(t *testing.T) {
	var events eventLog
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName}
	})
	for _, name := range []string{"mcp_workflow_web_search", "mcp_workflow_ask_user", "mcp_workflow_todo", "mcp_workflow_fetch_content"} {
		decision, err := f.host.policy().Decide(context.Background(), agent.PermissionRequest{
			SessionID: f.host.SessionID(),
			Request:   acp.PermissionRequest{SessionID: f.host.SessionID(), ToolCall: acp.ToolCallUpdate{Title: name, Kind: acp.ToolKindOther}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if decision.Verdict != agent.VerdictAllow {
			t.Fatalf("%s = %d (%s), want allow", name, decision.Verdict, decision.Reason)
		}
	}
	if got := events.count(EventAgentFallback); got != 0 {
		t.Fatalf("agent_fallback events = %d, want none", got)
	}
}

func TestBareNativePassthroughNamesStillFallBack(t *testing.T) {
	for _, name := range []string{"search_web", "ask_question"} {
		t.Run(name, func(t *testing.T) {
			var events eventLog
			f := newFixture(t, func(opts *Options) {
				opts.Events = events.sink
				opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName}
			})
			decision, err := f.host.policy().Decide(context.Background(), agent.PermissionRequest{
				SessionID: f.host.SessionID(),
				Request:   acp.PermissionRequest{SessionID: f.host.SessionID(), ToolCall: acp.ToolCallUpdate{Title: name, Kind: acp.ToolKindOther}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if decision.Verdict != agent.VerdictReject {
				t.Fatalf("%s = %d (%s), want reject", name, decision.Verdict, decision.Reason)
			}
			if got := events.count(EventAgentFallback); got != 1 {
				t.Fatalf("agent_fallback events = %d, want 1", got)
			}
			event, _ := events.first(EventAgentFallback)
			payload, ok := event.Data.(AgentFallback)
			if !ok || payload.Reason != "native tool "+name {
				t.Fatalf("agent_fallback payload = %+v", event.Data)
			}
		})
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
	rendered, err := agent.RenderAgyAgent(AgentSpec())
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

func callBridgeTool(t *testing.T, host *Host, tool string, args map[string]any) (testkit.BridgeResult, error) {
	t.Helper()
	return testkit.CallBridge(t.Context(), host.bridge.path, host.bridge.token, tool, args)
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
