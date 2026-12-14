package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/web"
)

type widgetLog struct {
	mu      sync.Mutex
	widgets []uiWidget
}

func (l *widgetLog) sink(event Event) {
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

func (l *uiLog) sink(event Event) {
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
	rendered, err := agyagent.Render(AgentSpec())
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
	client := web.New()
	client.DDGURL = server.URL + "/search"
	client.Env = func(string) string { return "" }
	f := newFixture(t, func(opts *Options) { opts.Web = client })
	return f, server
}

func TestWebToolsStageGating(t *testing.T) {
	f, _ := newWebFixture(t)
	result, err := callBridgeTool(t, f.host, web.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, ErrInactiveTool.Error()) {
		t.Fatalf("inactive search = %q (error %v)", result.Text, result.IsError)
	}
}

func TestWebToolsRunWhenActive(t *testing.T) {
	f, server := newWebFixture(t)
	f.host.SetActive(append(f.host.Active(), web.WebSearchToolName, web.FetchToolName))
	result, err := callBridgeTool(t, f.host, web.WebSearchToolName, map[string]any{"query": "go", "count": 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "https://ddg.test/") {
		t.Fatalf("search = %q (error %v)", result.Text, result.IsError)
	}
	result, err = callBridgeTool(t, f.host, web.FetchToolName, map[string]any{"url": server.URL + "/page"})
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
	if !result.IsError || !strings.Contains(result.Text, endminworkflow.ErrPreExecuteToolBlocked) {
		t.Fatalf("blocked ask_user = %q (error %v)", result.Text, result.IsError)
	}
}

func TestPrefixedPassthroughCallsAreAllowed(t *testing.T) {
	var events eventLog
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agyagent.Profile{Name: agyagent.AgentName}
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
				opts.AgentProfile = &agyagent.Profile{Name: agyagent.AgentName}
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
