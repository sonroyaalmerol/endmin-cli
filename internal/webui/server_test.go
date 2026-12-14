package webui

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
)

const liveTaskText = "ship the integration parser"

type liveEnv struct {
	t       *testing.T
	server  *Server
	core    *core.Core
	starter *acptest.Host
	repo    string
	http    *httptest.Server
}

func newLiveEnv(t *testing.T, script acptest.Script) *liveEnv {
	t.Helper()
	starter := acptest.NewHost()
	starter.SetScript(script)
	return newLiveEnvWithStarter(t, starter)
}

func newLiveEnvWithStarter(t *testing.T, starter *acptest.Host) *liveEnv {
	t.Helper()
	dir := t.TempDir()
	repo := acptest.GitRepo(t)
	logger := slog.New(slog.DiscardHandler)
	c, err := core.New(
		core.WithAgentDir(dir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(logger),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	s := New(c, Options{Logger: logger, AgentDir: dir, DefaultCwd: repo})
	ts := httptest.NewServer(s.Handler())
	env := &liveEnv{t: t, server: s, core: c, starter: starter, repo: repo, http: ts}
	t.Cleanup(func() {
		ts.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(shutdownCtx); err != nil {
			t.Errorf("core.Close: %v", err)
		}
		s.Close()
	})
	return env
}

func (e *liveEnv) do(req *http.Request) *http.Response {
	e.t.Helper()
	client := e.http.Client()
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	return resp
}

func (e *liveEnv) form(method, path string, values url.Values) *http.Request {
	e.t.Helper()
	req, err := http.NewRequest(method, e.http.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func (e *liveEnv) startRun(text string) string {
	e.t.Helper()
	req := e.form(http.MethodPost, "/runs", url.Values{"text": {text}, "cwd": {e.repo}})
	req.Header.Set("HX-Request", "true")
	resp := e.do(req)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		e.t.Fatalf("POST /runs status = %d body = %s", resp.StatusCode, body)
	}
	location := resp.Header.Get("HX-Redirect")
	if !strings.HasPrefix(location, "/workspace/") {
		e.t.Fatalf("HX-Redirect = %q", location)
	}
	id := strings.TrimPrefix(location, "/workspace/")
	if id == "" {
		e.t.Fatal("empty run id")
	}
	return id
}

func (e *liveEnv) record(id string) *record {
	e.t.Helper()
	rec, ok := e.server.store.get(id)
	if !ok {
		e.t.Fatalf("record %q not found", id)
	}
	return rec
}

func getBody(t *testing.T, env *liveEnv, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.http.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp := env.do(req)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d body = %s", path, resp.StatusCode, body)
	}
	return string(body)
}

func TestLiveStartRunAndWorkspace(t *testing.T) {
	env := newLiveEnv(t, acptest.Script{Delay: 5 * time.Millisecond})
	id := env.startRun(liveTaskText)
	body := getBody(t, env, "/workspace/"+url.PathEscape(id))
	if !strings.Contains(body, liveTaskText) {
		t.Fatalf("workspace body missing task text")
	}
	if !strings.Contains(body, id) {
		t.Fatalf("workspace body missing run id")
	}
}

func TestLiveStreamEmitsItems(t *testing.T) {
	env := newLiveEnv(t, acptest.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"streamed integration answer"}})
	id := env.startRun(liveTaskText)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.http.URL+"/runs/"+url.PathEscape(id)+"/stream", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp := env.do(req)
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q", got)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	event := ""
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if event == "item" && strings.Contains(strings.Join(data, "\n"), "streamed integration answer") {
				return
			}
			event = ""
			data = data[:0]
			continue
		}
		if value, ok := strings.CutPrefix(line, "event: "); ok {
			event = value
			continue
		}
		if value, ok := strings.CutPrefix(line, "data: "); ok {
			data = append(data, value)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("stream read: %v", err)
	}
	t.Fatal("stream ended before the assistant item arrived")
}

func TestLivePermissionRoundTrip(t *testing.T) {
	starter := acptest.NewHost()
	script, errs := acptest.ProbeScript(5*time.Millisecond, "call-exec", starter)
	starter.SetScript(script)
	env := newLiveEnvWithStarter(t, starter)
	id := env.startRun(liveTaskText)
	rec := env.record(id)

	acptest.WaitFor(t, 20*time.Second, func() bool {
		return rec.status().Pending > 0
	}, "the pending permission")

	reqID := ""
	for _, it := range mustSnapshot(t, rec) {
		if it.Permission != nil && !it.Permission.Resolved {
			reqID = it.Permission.RequestID
		}
	}
	if reqID == "" {
		t.Fatal("no pending permission request id")
	}

	body := getBody(t, env, "/workspace/"+url.PathEscape(id))
	if !strings.Contains(body, "allow-once") {
		t.Fatal("workspace body missing the allow-once action")
	}
	if !strings.Contains(body, "/permissions/"+url.PathEscape(reqID)) {
		t.Fatalf("workspace body missing the permission endpoint for %q", reqID)
	}

	resp := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/permissions/"+url.PathEscape(reqID), url.Values{"option": {"allow-once"}}))
	responseBody, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read permission response: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("permission status = %d body = %s", resp.StatusCode, responseBody)
	}
	if err := errs.First(); err != nil {
		t.Fatalf("probe script: %v", err)
	}

	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	acptest.WaitFor(t, 10*time.Second, func() bool {
		for _, outcome := range fake.Outcomes() {
			if outcome.Outcome == acp.PermissionSelected && outcome.OptionID == "allow-once" {
				return true
			}
		}
		return false
	}, "the allow-once outcome")
}

func mustSnapshot(t *testing.T, rec *record) []itemView {
	t.Helper()
	items, _, _, _ := rec.snapshot(0)
	return items
}

func TestLiveInputAndErrors(t *testing.T) {
	env := newLiveEnv(t, acptest.Script{Delay: 5 * time.Millisecond})
	id := env.startRun(liveTaskText)

	steer := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"focus on tests"}, "mode": {core.DeliverAsSteer}})
	steerResp := env.do(steer)
	steerBody, _ := io.ReadAll(steerResp.Body)
	_ = steerResp.Body.Close()
	if steerResp.StatusCode != http.StatusOK {
		t.Fatalf("steer status = %d body = %s", steerResp.StatusCode, steerBody)
	}

	followUp := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"then summarize"}, "mode": {core.DeliverAsFollowUp}})
	followResp := env.do(followUp)
	followBody, _ := io.ReadAll(followResp.Body)
	_ = followResp.Body.Close()
	if followResp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up status = %d body = %s", followResp.StatusCode, followBody)
	}

	missing := env.do(env.form(http.MethodPost, "/runs/unknown-run/input", url.Values{"text": {"hello"}}))
	_ = missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown run status = %d, want 404", missing.StatusCode)
	}

	crossSite := env.form(http.MethodPost, "/runs", url.Values{"text": {liveTaskText}, "cwd": {env.repo}})
	crossSite.Header.Set("HX-Request", "true")
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	crossResp := env.do(crossSite)
	_ = crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site status = %d, want 403", crossResp.StatusCode)
	}
}

func TestLiveInputKeepsSubmittedMode(t *testing.T) {
	env := newLiveEnv(t, acptest.Script{Delay: 5 * time.Millisecond})
	id := env.startRun(liveTaskText)

	req := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"then summarize"}, "mode": {"followup"}})
	resp := env.do(req)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("input status = %d body = %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `value="followUp" selected`) {
		t.Fatalf("composer did not keep the followUp mode: %s", body)
	}

	rec, ok := env.server.store.get(id)
	if !ok {
		t.Fatal("record not found")
	}
	found := false
	for _, item := range mustSnapshot(t, rec) {
		if item.Kind == "user" && item.Text == "then summarize" && item.Mode == core.DeliverAsFollowUp {
			found = true
		}
	}
	if !found {
		t.Fatal("follow-up was not recorded with the followUp mode")
	}
}
