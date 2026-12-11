package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
)

func TestDemoServer(t *testing.T) {
	addr := strings.TrimSpace(os.Getenv("ENDMIN_WEBUI_DEMO_ADDR"))
	if addr == "" {
		t.Skip("set ENDMIN_WEBUI_DEMO_ADDR to run the webui demo server")
	}

	dir := t.TempDir()
	repo := acptest.GitRepo(t)
	logger := slog.New(slog.DiscardHandler)
	starter := acptest.NewHost()
	c, err := core.New(
		core.WithAgentDir(dir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(logger),
		core.WithCancelGrace(500*time.Millisecond),
		core.WithPermissionTimeout(30*time.Minute),
	)
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	s := New(c, Options{Logger: logger, AgentDir: dir, DefaultCwd: repo})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.Close(ctx)
		s.Close()
	}()

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	server := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		_ = server.Shutdown(context.Background())
	}()

	base := "http://" + listener.Addr().String()
	seed := func(text string, script acptest.Script, usage usageTotals, failed bool) string {
		starter.SetScript(script)
		id := demoStartRun(t, base, repo, text)
		demoWaitIdle(t, s, id)
		demoCloseRun(t, base, id)
		rec := demoWaitEnded(t, s, id)
		rec.mu.Lock()
		rec.started = time.Now().Add(-time.Duration(40+len(text)*3) * time.Second)
		rec.endedAt = rec.started.Add(time.Duration(9+len(text)%20) * time.Second)
		if usage.Used > 0 {
			rec.usage = usage
		}
		if failed {
			rec.failed = true
			rec.errors = 2
		}
		rec.mu.Unlock()
		return id
	}

	seed("Refactor the SSE resume path so reconnects replay the pending item buffer", acptest.Script{
		Delay:         20 * time.Millisecond,
		MessageChunks: []string{"Reconnect handling now tracks the last sequence and replays the tail."},
		ToolCalls: []acp.ToolCall{
			demoEditCall("call-seed-edit", "internal/webui/sse.go",
				"func (s *Server) stream(w http.ResponseWriter, r *http.Request, rec *record) {\n\tsince := parseSince(r)\n",
				"func (s *Server) stream(w http.ResponseWriter, r *http.Request, rec *record) {\n\tsince := parseSince(r)\n\treplay := rec.snapshot(since)\n"),
			demoExecCall("call-seed-test", "go test ./internal/webui/...",
				"ok  github.com/sonroyaalmerol/endmin-cli/internal/webui  0.42s"),
		},
	}, usageTotals{Used: 48213, Size: 131072, Prompt: 1820, Completion: 340}, false)

	seed("Add decode coverage for permission, check and policy events", acptest.Script{
		Delay:         20 * time.Millisecond,
		MessageChunks: []string{"Covered the remaining decode paths with table tests."},
		ToolCalls: []acp.ToolCall{
			demoEditCall("call-seed-diff", "internal/webui/decode_test.go",
				"func TestDecodeEvent(t *testing.T) {\n\tcases := []struct{ name string }{}\n",
				"func TestDecodeEvent(t *testing.T) {\n\tcases := []struct{ name string }{\n\t\t{name: \"permission\"},\n\t\t{name: \"check\"},\n\t}\n"),
		},
	}, usageTotals{Used: 31044, Size: 131072, Prompt: 990, Completion: 210}, false)

	seed("Verify the templ regeneration stays clean in CI", acptest.Script{
		Delay:         20 * time.Millisecond,
		MessageChunks: []string{"The generated templates diverged; the check failed."},
		ToolCalls: []acp.ToolCall{
			demoExecCall("call-seed-fail", "go tool templ generate -path internal/webui/views && git diff --exit-code",
				"internal/webui/views/workspace_templ.go: modified\nexit status 1"),
		},
	}, usageTotals{Used: 12003, Size: 131072, Prompt: 300, Completion: 80}, true)

	liveScript := acptest.Script{
		Delay: 30 * time.Minute,
		MessageChunks: []string{
			"I'll audit the workspace layout, then ",
			"fix the composer overflow and the mobile grid so the diff pane keeps a sane height.",
		},
		ThoughtChunks: []string{
			"The right aside is 390px but the footer row is wider than the panel. ",
			"Stack the cwd field on its own row and let the selects share the next row with Execute.",
		},
		ToolCalls: []acp.ToolCall{
			demoExecCall("call-live-scan", "rg -n \"composer-foot|grid-template-columns\" internal/webui/static/app.css",
				"612:.composer-foot {\n613:  display: flex;\n...\n214:    grid-template-columns: 240px minmax(0, 1fr) 390px;"),
			demoEditCall("call-live-edit", "internal/webui/static/app.css",
				".composer-foot {\n  display: flex;\n  align-items: center;\n  justify-content: space-between;\n",
				".composer-foot {\n  display: grid;\n  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);\n  gap: var(--gutter-sm);\n"),
			demoEditCall("call-live-edit-two", "internal/webui/views/workspace.templ",
				"<div class=\"composer-foot\">\n\t<input name=\"cwd\" value={ c.Cwd } aria-label=\"Working directory\"/>\n",
				"<div class=\"composer-foot\">\n\t<input class=\"composer-cwd\" name=\"cwd\" value={ c.Cwd } aria-label=\"Working directory\"/>\n"),
		},
		PlanEntries: []acp.PlanEntry{
			{Content: "Reproduce the overflow at 1440 and 390px", Status: "completed", Priority: "high"},
			{Content: "Rework the composer footer grid", Status: "in_progress", Priority: "high"},
			{Content: "Verify empty, live and finished states", Status: "pending", Priority: "medium"},
		},
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: "call-live-perm",
				Title:      "Approve a web search",
				Name:       "web_search",
				Kind:       acp.ToolKindOther,
				Status:     acp.ToolStatusPending,
			},
		},
	}
	starter.SetScript(liveScript)
	liveID := demoStartRun(t, base, repo, "Resolve the workspace overflow and align the config page")
	demoWaitStarted(t, s, liveID)
	rec, ok := s.store.get(liveID)
	if ok {
		rec.mu.Lock()
		rec.seq++
		it := rec.newItem(kindCheck, "")
		it.Check = &checkView{
			Stage:    "execute",
			Scope:    "internal/webui",
			Checks:   []string{"go test ./internal/webui/...", "go vet ./internal/webui/..."},
			Finished: true,
			Passed:   14,
		}
		it.Updated = rec.seq
		rec.recountChecksLocked()
		rec.notifyLocked()
		rec.mu.Unlock()
	}

	fmt.Printf("webui demo server listening on %s (live run %s)\n", base, liveID)
	select {}
}

func demoStartRun(t *testing.T, base, repo, text string) string {
	t.Helper()
	values := url.Values{"text": {text}, "cwd": {repo}, "mode": {""}}
	req, err := http.NewRequest(http.MethodPost, base+"/runs", strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /runs: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	location := resp.Header.Get("HX-Redirect")
	id := strings.TrimPrefix(location, "/workspace/")
	if id == "" || id == location {
		t.Fatalf("POST /runs redirect = %q", location)
	}
	return id
}

func demoWaitEnded(t *testing.T, s *Server, id string) *record {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		rec, ok := s.store.get(id)
		if ok && rec.isEnded() {
			return rec
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run %s did not end", id)
	return nil
}

func demoWaitIdle(t *testing.T, s *Server, id string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if rec, ok := s.store.get(id); ok {
			if status := rec.status(); status.Status == core.StatusIdle || status.Status == core.StatusFailed {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run %s never reached idle", id)
}

func demoCloseRun(t *testing.T, base, id string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/runs/"+url.PathEscape(id)+"/close", nil)
	if err != nil {
		t.Fatalf("new close request: %v", err)
	}
	req.Header.Set("HX-Request", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /runs/%s/close: %v", id, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("close run status = %d body = %s", resp.StatusCode, body)
	}
}

func demoWaitStarted(t *testing.T, s *Server, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rec, ok := s.store.get(id)
		if ok {
			items, _, _, _ := rec.snapshot(0)
			if len(items) > 0 {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run %s produced no items", id)
}

func demoEditCall(id, path, oldText, newText string) acp.ToolCall {
	return acp.ToolCall{
		ToolCallID: id,
		Title:      path,
		Name:       "custom_tool",
		Kind:       acp.ToolKindEdit,
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "diff",
			Path:    path,
			OldText: strPtr(oldText),
			NewText: newText,
		}},
		Locations: []acp.ToolCallLocation{{Path: path}},
	}
}

func demoExecCall(id, command, output string) acp.ToolCall {
	rawInput, _ := json.Marshal(map[string]string{"command": command})
	rawOutput, _ := json.Marshal(map[string]string{"output": output})
	return acp.ToolCall{
		ToolCallID: id,
		Title:      command,
		Name:       "execute",
		Kind:       acp.ToolKindExecute,
		Status:     acp.ToolStatusCompleted,
		RawInput:   rawInput,
		RawOutput:  rawOutput,
	}
}

func strPtr(value string) *string {
	return &value
}
