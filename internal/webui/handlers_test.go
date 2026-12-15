package webui

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func newTestServer(t *testing.T) (*Server, *core.Core, string) {
	t.Helper()
	dir := t.TempDir()
	c, err := core.New(core.WithAgentDir(dir))
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	s := New(c, Options{
		Logger:     slog.New(slog.DiscardHandler),
		AgentDir:   dir,
		DefaultCwd: dir,
		AddDirs:    []string{dir + "/extra"},
	})
	t.Cleanup(s.Close)
	return s, c, dir
}

func addSyntheticRecord(t *testing.T, s *Server, id string, events ...core.Event) *record {
	t.Helper()
	ch := make(chan core.Event, 64)
	rec := newRecord(ch, nil, id, core.Task{Text: "refactor the widget"}, time.Now())
	s.store.add(rec)
	for _, event := range events {
		ch <- event
	}
	close(ch)
	eventually(t, rec.isEnded)
	return rec
}

func get(t *testing.T, s *Server, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for key, value := range header {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func TestHistoryPageAndTrace(t *testing.T) {
	s, _, dir := newTestServer(t)
	addSyntheticRecord(t, s, "run-history",
		core.Event{Type: "tools_update", Time: time.Now(), Data: map[string]any{"tools": []string{"read_file", "grep"}}},
		core.Event{Type: "policy_violation", Time: time.Now(), Data: map[string]any{"reason": "writes outside cwd"}},
	)

	page := get(t, s, "/history", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /history status = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{historyBanner, "run-history", "refactor the widget", "Agent Run History"} {
		if !strings.Contains(body, want) {
			t.Fatalf("history body missing %q", want)
		}
	}

	filtered := get(t, s, "/history?status=running", map[string]string{"HX-Request": "true"})
	if filtered.Code != http.StatusOK {
		t.Fatalf("GET /history fragment status = %d", filtered.Code)
	}
	if strings.Contains(filtered.Body.String(), "<html") {
		t.Fatal("fragment response contains a full page")
	}
	if strings.Contains(filtered.Body.String(), "run-history") {
		t.Fatal("status filter should exclude the closed run")
	}

	trace := get(t, s, "/history/run-history", nil)
	if trace.Code != http.StatusOK {
		t.Fatalf("GET /history/{id} status = %d", trace.Code)
	}
	traceBody := trace.Body.String()
	for _, want := range []string{"TRACE // run-history", "tools_update", "policy_violation"} {
		if !strings.Contains(traceBody, want) {
			t.Fatalf("trace body missing %q", want)
		}
	}

	fragment := get(t, s, "/history/run-history?type=policy_violation", map[string]string{"HX-Request": "true"})
	if fragment.Code != http.StatusOK {
		t.Fatalf("trace fragment status = %d", fragment.Code)
	}
	fragmentBody := fragment.Body.String()
	if !strings.Contains(fragmentBody, "policy_violation") {
		t.Fatal("filtered trace is missing the policy event")
	}
	if got := strings.Count(fragmentBody, "trace-row"); got != 1 {
		t.Fatalf("filtered trace rows = %d, want 1", got)
	}

	if missing := get(t, s, "/history/unknown", nil); missing.Code != http.StatusNotFound {
		t.Fatalf("unknown run status = %d, want 404", missing.Code)
	}

	routing := dir + "/workflow-models.json"
	config := get(t, s, "/config", nil)
	if config.Code != http.StatusOK {
		t.Fatalf("GET /config status = %d", config.Code)
	}
	configBody := config.Body.String()
	for _, want := range []string{"Model Routing", "Execution Policies", "MCP Tooling", "Danger Zone", "No custom policies installed", "read_file", "Not reported by core.", "No workflow-models.json in " + dir, dir + "/extra"} {
		if !strings.Contains(configBody, want) {
			t.Fatalf("config body missing %q", want)
		}
	}
	if strings.Contains(configBody, routing) {
		t.Fatal("config should not invent a routing file")
	}
	if !strings.Contains(configBody, "policy violations across recorded runs: 1") {
		t.Fatal("config policy violation count missing")
	}
}

func TestConfigDangerZone(t *testing.T) {
	s, _, _ := newTestServer(t)
	post := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		s.Handler().ServeHTTP(recorder, req)
		return recorder
	}
	aborted := post("/config/abort-all")
	if aborted.Code != http.StatusOK || !strings.Contains(aborted.Body.String(), "No live runs to abort") {
		t.Fatalf("abort-all = %d %q", aborted.Code, aborted.Body.String())
	}
	closed := post("/config/close-finished")
	if closed.Code != http.StatusOK || !strings.Contains(closed.Body.String(), "No finished runs to close") {
		t.Fatalf("close-finished = %d %q", closed.Code, closed.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/config/abort-all", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST status = %d, want 403", recorder.Code)
	}
}

func TestStreamResumesFromLastEventID(t *testing.T) {
	s, _, _ := newTestServer(t)
	rec := addSyntheticRecord(t, s, "run-stream",
		core.Event{Type: "message_chunk", Time: time.Now(), Data: map[string]any{"content": map[string]any{"type": "text", "text": "first"}}},
		core.Event{Type: "turn_end", Time: time.Now(), Data: map[string]any{"stopReason": "end_turn"}},
		core.Event{Type: "message_chunk", Time: time.Now(), Data: map[string]any{"content": map[string]any{"type": "text", "text": "second"}}},
	)
	items, _, _, seq := rec.snapshot(0)
	if len(items) != 2 {
		t.Fatalf("synthetic record items = %d, want 2", len(items))
	}

	page := get(t, s, "/runs/run-stream/stream?seq=0&n=2", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("stream status = %d", page.Code)
	}
	pageBody := page.Body.String()
	if got := strings.Count(pageBody, "hx-swap-oob"); got != 5 {
		t.Fatalf("page-load reconnect OOB count = %d, want 5", got)
	}
	for _, want := range []string{`id="conversation-header"`, `id="overview"`, `id="run-summary"`, `hx-swap-oob="outerHTML"`} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("page-load reconnect body missing %q", want)
		}
	}

	resumed := get(t, s, "/runs/run-stream/stream?seq=0&n=2", map[string]string{
		"Last-Event-ID": eventID(0, 1),
	})
	body := resumed.Body.String()
	if !strings.Contains(body, "id: ") {
		t.Fatal("stream events are missing id lines")
	}
	if got := strings.Count(body, "hx-swap-oob"); got != 4 {
		t.Fatalf("resumed OOB count = %d, want 4", got)
	}
	if !strings.Contains(body, "second") {
		t.Fatal("resumed stream did not append the new item")
	}
	if !strings.Contains(body, "event: end") {
		t.Fatal("stream did not close out with an end event")
	}
	if seq == 0 {
		t.Fatal("synthetic record sequence was not advanced")
	}
}

func TestHistoryMetricsEmpty(t *testing.T) {
	metrics := historyMetrics(nil)
	if len(metrics) != 4 {
		t.Fatalf("metrics = %d, want 4", len(metrics))
	}
	if metrics[0].Value != "0" || metrics[1].Value != "—" || metrics[3].Value != "—" {
		t.Fatalf("unexpected empty metrics %+v", metrics)
	}
	raw, _ := json.Marshal(metrics)
	if strings.Contains(string(raw), "cost") {
		t.Fatal("metrics must not report cost")
	}
}

func TestStreamSendsPaneUpdates(t *testing.T) {
	s, _, _ := newTestServer(t)
	old := "a\n"
	rec := addSyntheticRecord(t, s, "run-panes",
		core.Event{Type: "tool_call", Time: time.Now(), Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Title:      "edit main.go",
			Kind:       acp.ToolKindEdit,
			Status:     "completed",
			Content: []acp.ToolCallContent{{
				Type:    "diff",
				Path:    "main.go",
				OldText: &old,
				NewText: "b\n",
			}},
		}},
	)
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	body := get(t, s, "/runs/run-panes/stream?seq=0&n=1", nil).Body.String()
	for _, want := range []string{`id="panel-review"`, `id="panel-terminal"`, `id="panel-checks"`, `hx-swap-oob="innerHTML"`, `id="conversation-header"`, `id="overview"`, `id="run-summary"`, "main.go"} {
		if !strings.Contains(body, want) {
			t.Fatalf("pane stream missing %q", want)
		}
	}
}

func TestStartRunParsesAddDirs(t *testing.T) {
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	extra := t.TempDir()
	value := env.repo + "/one\n" + extra + ",\n" + env.repo + "/two\n\n"
	req := env.form(http.MethodPost, "/runs", url.Values{
		"text":     {"with additional directories"},
		"cwd":      {env.repo},
		"add_dirs": {value},
	})
	req.Header.Set("HX-Request", "true")
	resp := env.do(req)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs status = %d", resp.StatusCode)
	}
	location := resp.Header.Get("HX-Redirect")
	if !strings.HasPrefix(location, "/workspace/") {
		t.Fatalf("HX-Redirect = %q", location)
	}
	rec := env.record(strings.TrimPrefix(location, "/workspace/"))
	want := []string{env.repo + "/one", extra, env.repo + "/two"}
	if len(rec.task.AddDirs) != len(want) {
		t.Fatalf("add dirs = %v, want %v", rec.task.AddDirs, want)
	}
	for i := range want {
		if rec.task.AddDirs[i] != want[i] {
			t.Fatalf("add dirs = %v, want %v", rec.task.AddDirs, want)
		}
	}
}

type blockingAborter struct {
	started chan struct{}
	release chan struct{}
	err     error
}

func newBlockingAborter(err error) *blockingAborter {
	return &blockingAborter{started: make(chan struct{}), release: make(chan struct{}), err: err}
}

func (b *blockingAborter) Abort(context.Context) error {
	close(b.started)
	<-b.release
	return b.err
}

func TestAbortReturnsBeforeTheCoreAbortCompletes(t *testing.T) {
	s, _, _ := newTestServer(t)
	rec := newRecord(make(chan core.Event), nil, "run-abort", core.Task{Text: "abort"}, s.now())
	blocker := newBlockingAborter(errors.New("cancel timed out"))
	start := time.Now()
	s.abortRun(t.Context(), rec, blocker)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("abort handler blocked for %s", elapsed)
	}
	startTimer := time.NewTimer(time.Second)
	defer startTimer.Stop()
	select {
	case <-blocker.started:
	case <-startTimer.C:
		t.Fatal("core abort was not started")
	}
	if rec.isEnded() {
		t.Fatal("abort ended the record")
	}
	close(blocker.release)
	eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, it := range rec.items {
			if it.Text == "Abort failed" {
				return true
			}
		}
		return false
	})
}

func TestAbortAllRespondsWithoutWaiting(t *testing.T) {
	s, _, _ := newTestServer(t)
	blocker := newBlockingAborter(nil)
	rec := newRecord(make(chan core.Event), nil, "run-abort-all", core.Task{Text: "abort"}, s.now())
	start := time.Now()
	s.abortRun(t.Context(), rec, blocker)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("abort-all helper blocked for %s", elapsed)
	}
	startTimer := time.NewTimer(time.Second)
	defer startTimer.Stop()
	select {
	case <-blocker.started:
	case <-startTimer.C:
		t.Fatal("core abort was not started")
	}
	close(blocker.release)
}

func TestStoreContainsRecordPanic(t *testing.T) {
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(logger) })
	s := newStore(1)
	rec := newRecord(nil, nil, "run-panic", core.Task{}, time.Now())
	rec.run = &core.Run{}
	s.add(rec)
	s.close()
}

func TestToolInspectorShowsInputAndKindLabel(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-tool",
		core.Event{Type: "tool_call", Time: time.Now(), Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Name:       "discover_worker",
			Title:      "mcp_endmin_workflow_discover_worker",
			Kind:       acp.ToolKindOther,
			RawInput:   json.RawMessage(`{"task":"find <script>alert(1)</script>"}`),
		}},
	)
	page := get(t, s, "/runs/run-tool/tools/call-1", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET tool status = %d", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, "INPUT") {
		t.Fatal("tool page missing input section")
	}
	if !strings.Contains(body, "&#34;task&#34;") || !strings.Contains(body, "find") {
		t.Fatalf("tool input missing or not escaped: %s", body)
	}
	if !strings.Contains(body, "TOOL // discover_worker") {
		t.Fatalf("tool page did not fall back to the tool name for kind other: %s", body)
	}
}

func TestWorkspaceComposerDefaultsToFollowUpWhenIdle(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-idle")
	page := get(t, s, "/workspace/run-idle", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET run status = %d", page.Code)
	}
	if !strings.Contains(page.Body.String(), `value="followUp" selected`) {
		t.Fatal("idle composer did not select followUp")
	}
}

func TestWorkspaceConversationChrome(t *testing.T) {
	s, _, _ := newTestServer(t)
	old := "a\n"
	path := "/tmp/agent/runs/run-chrome/04_execute/execution.md"
	rec := addSyntheticRecord(t, s, "run-chrome",
		core.Event{Type: eventMessageChunk, Time: time.Now(), Data: map[string]any{"content": map[string]any{"type": "text", "text": "All checks are green."}}},
		core.Event{Type: eventToolCall, Time: time.Now(), Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Title:      "edit main.go",
			Kind:       acp.ToolKindEdit,
			Status:     acp.ToolStatusCompleted,
			Content:    []acp.ToolCallContent{{Type: "diff", Path: "main.go", OldText: &old, NewText: "b\n"}},
		}},
		core.Event{Type: eventUINotify, Time: time.Now(), Data: map[string]any{"level": "info", "message": "Workflow complete: " + path}},
	)
	rec.mu.Lock()
	rec.started = rec.started.Add(-time.Second)
	rec.mu.Unlock()
	body := get(t, s, "/workspace/run-chrome", nil).Body.String()
	if !regexp.MustCompile(`\bin \d+(ms|s)\b`).MatchString(body) {
		t.Fatalf("workspace body missing completion duration: %s", body)
	}
	for _, want := range []string{
		`id="sidebar"`,
		"New conversation",
		`id="conversation-header"`,
		`id="conversation-title"`,
		`id="conversation-status"`,
		"COMPLETED",
		`data-run-state="completed"`,
		`data-run-live="false"`,
		`id="conv-run-chrome"`,
		`id="stream"`,
		"/workspace/run-chrome",
		`id="run-summary"`,
		"Run summary",
		"Workflow complete",
		"/workflow/file?path=runs%2Frun-chrome%2F04_execute%2Fexecution.md",
		`id="overview"`,
		"Modified Files",
		"Edited",
		`id="side-panel"`,
		`data-tab="review"`,
		`id="panel-review"`,
		`data-persist="tool-call-1"`,
		"All checks are green.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("workspace body missing %q", want)
		}
	}
	for _, unwanted := range []string{`id="files"`, `id="inspector"`, `id="drawer-terminal"`, "Operator Stream", "Workspace Tree", "DirectiveAnnotation"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("workspace body still contains %q", unwanted)
		}
	}
}

func TestWorkspacePermissionCardIsProminent(t *testing.T) {
	s, _, _ := newTestServer(t)
	rec, ch := startRecord(t, "run-perm-card")
	defer close(ch)
	s.store.add(rec)
	ch <- core.Event{Type: eventPermissionRequest, Time: time.Now(), Data: agent.PermissionPrompt{
		RequestID: "perm-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindExecute, Title: "run tests"},
		Options:   []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}}
	eventually(t, func() bool {
		return rec.status().Pending == 1
	})
	body := get(t, s, "/workspace/run-perm-card", nil).Body.String()
	for _, want := range []string{"Needs your input", "border-endfield-volt", "allow-once", `hx-target="#item-permission-perm-1"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("permission card missing %q", want)
		}
	}
}

func TestWorkspaceWelcomeComposer(t *testing.T) {
	s, _, _ := newTestServer(t)
	body := get(t, s, "/workspace", nil).Body.String()
	for _, want := range []string{
		"What should Endmin do?",
		"New conversation",
		`hx-post="/runs"`,
		`name="text"`,
		`name="cwd"`,
		`name="add_dirs"`,
		`name="model"`,
		`name="effort"`,
		"No conversations yet.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("welcome body missing %q", want)
		}
	}
}

func TestConversationsEndpointSharesState(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-conv")
	body := get(t, s, "/workspace/conversations?active=run-conv", nil).Body.String()
	for _, want := range []string{
		`id="conversation-list"`,
		`hx-trigger="every 5s"`,
		`hx-swap="outerHTML"`,
		`id="conv-run-conv"`,
		`aria-current="page"`,
		"COMPLETED",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("conversations body missing %q", want)
		}
	}
	if strings.Contains(body, "<html") {
		t.Fatal("conversations endpoint returned a full page")
	}
}

func TestStartRunShowsThePrimaryModelErrorInTheComposer(t *testing.T) {
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["ollama-cloud/glm-5"]}}`)); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithLogger(logger),
		core.WithSettings(store),
		core.WithoutAntigravity(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Errorf("core.Close: %v", err)
		}
	})
	s := New(c, Options{Logger: logger, AgentDir: dir, DefaultCwd: dir, Settings: store})
	t.Cleanup(s.Close)
	form := url.Values{"text": {"plan the rewrite"}, "cwd": {dir}}
	req := httptest.NewRequest(http.MethodPost, "/runs", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("HX-Retarget"); got != "#composer" {
		t.Fatalf("HX-Retarget = %q, want #composer", got)
	}
	body := recorder.Body.String()
	want := "Primary model: no runnable model — ollama-cloud/glm-5: no API key (Settings → Providers → Ollama Cloud)"
	for _, fragment := range []string{`id="composer"`, `role="alert"`, want, "plan the rewrite"} {
		if !strings.Contains(body, fragment) {
			t.Fatalf("composer body missing %q", fragment)
		}
	}
}
