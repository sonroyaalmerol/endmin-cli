package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	corepkg "github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const liveTaskText = "ship the integration parser"

type liveEnv struct {
	t       *testing.T
	server  *Server
	core    *corepkg.Core
	starter *testkit.ACPHost
	repo    string
	http    *httptest.Server
}

func newLiveEnv(t *testing.T, script testkit.Script) *liveEnv {
	t.Helper()
	starter := testkit.NewACPHost()
	starter.SetScript(script)
	return newLiveEnvWithStarter(t, starter)
}

func newLiveEnvWithStarter(t *testing.T, starter *testkit.ACPHost) *liveEnv {
	t.Helper()
	dir := t.TempDir()
	repo := testkit.GitRepo(t)
	logger := slog.New(slog.DiscardHandler)
	c, err := corepkg.New(
		corepkg.WithAgentDir(dir),
		corepkg.WithStarter(starter.Starter()),
		corepkg.WithLogger(logger),
		corepkg.WithCancelGrace(500*time.Millisecond),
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
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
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
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"streamed integration answer"}})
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
	starter := testkit.NewACPHost()
	script, errs := testkit.ProbeScript(5*time.Millisecond, "call-exec", starter)
	starter.SetScript(script)
	env := newLiveEnvWithStarter(t, starter)
	id := env.startRun(liveTaskText)
	rec := env.record(id)

	testkit.WaitFor(t, 20*time.Second, func() bool {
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
	testkit.WaitFor(t, 10*time.Second, func() bool {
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
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	id := env.startRun(liveTaskText)

	steer := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"focus on tests"}, "mode": {corepkg.DeliverAsSteer}})
	steerResp := env.do(steer)
	steerBody, _ := io.ReadAll(steerResp.Body)
	_ = steerResp.Body.Close()
	if steerResp.StatusCode != http.StatusOK {
		t.Fatalf("steer status = %d body = %s", steerResp.StatusCode, steerBody)
	}

	followUp := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"then summarize"}, "mode": {corepkg.DeliverAsFollowUp}})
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
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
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
	testkit.WaitFor(t, 10*time.Second, func() bool {
		for _, item := range mustSnapshot(t, rec) {
			if item.Kind == "user" && item.Text == "then summarize" && item.Mode == corepkg.DeliverAsFollowUp {
				return true
			}
		}
		return false
	}, "the delivered follow-up user line")
}

func waitActivePrompt(t *testing.T, env *liveEnv) {
	t.Helper()
	testkit.WaitFor(t, 10*time.Second, func() bool {
		fake := env.starter.Fake()
		return fake != nil && fake.ActivePrompts() > 0
	}, "the active prompt")
}

func TestWorkspaceQueueListRendersGroups(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-queue",
		corepkg.Event{Type: eventQueueUpdate, Time: time.Now(), Data: corepkg.Queue{
			Steering: []string{"steer alpha"},
			FollowUp: []string{"follow beta"},
		}},
	)
	page := get(t, s, "/workspace/run-queue", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET workspace status = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{
		`id="queue-panel"`,
		`data-queue-count="2"`,
		"Steering",
		"steer alpha",
		"Follow-up",
		"follow beta",
		`data-queue-restore`,
		`hx-post="/runs/run-queue/queue/clear"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("workspace body missing %q", want)
		}
	}
}

func TestWorkspaceRunRendersQueueRestoreSignalTarget(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-restore",
		corepkg.Event{Type: eventQueueUpdate, Time: time.Now(), Data: corepkg.Queue{
			Steering: []string{"steer alpha"},
		}},
	)
	page := get(t, s, "/workspace/run-restore", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET workspace status = %d", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, `<div id="queue-restored-signal" hidden></div>`) {
		t.Fatal("workspace body missing queue restore signal placeholder")
	}
}

func TestClearQueueEndpointReturnsTexts(t *testing.T) {
	env := newLiveEnv(t, testkit.Script{Delay: 2 * time.Second, MessageChunks: []string{"working"}})
	id := env.startRun(liveTaskText)
	waitActivePrompt(t, env)

	steer := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"steer one"}, "mode": {corepkg.DeliverAsSteer}}))
	_ = steer.Body.Close()
	if steer.StatusCode != http.StatusOK {
		t.Fatalf("steer status = %d", steer.StatusCode)
	}
	follow := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"follow one"}, "mode": {corepkg.DeliverAsFollowUp}}))
	_ = follow.Body.Close()
	if follow.StatusCode != http.StatusOK {
		t.Fatalf("follow-up status = %d", follow.StatusCode)
	}
	rec := env.record(id)
	for _, item := range mustSnapshot(t, rec) {
		if item.Kind == "user" {
			t.Fatalf("optimistic user line recorded before delivery: %+v", item)
		}
	}

	clear := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/queue/clear", nil))
	body, err := io.ReadAll(clear.Body)
	_ = clear.Body.Close()
	if err != nil {
		t.Fatalf("read clear response: %v", err)
	}
	if clear.StatusCode != http.StatusOK {
		t.Fatalf("clear status = %d body = %s", clear.StatusCode, body)
	}
	var got corepkg.Queue
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode clear response %q: %v", body, err)
	}
	if len(got.Steering) != 1 || got.Steering[0] != "steer one" {
		t.Fatalf("steering = %#v", got.Steering)
	}
	if len(got.FollowUp) != 1 || got.FollowUp[0] != "follow one" {
		t.Fatalf("follow-up = %#v", got.FollowUp)
	}
}

func TestAbortReturnsQueueTexts(t *testing.T) {
	env := newLiveEnv(t, testkit.Script{Delay: 2 * time.Second, MessageChunks: []string{"working"}})
	id := env.startRun(liveTaskText)
	waitActivePrompt(t, env)

	steer := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"steer abort"}, "mode": {corepkg.DeliverAsSteer}}))
	_ = steer.Body.Close()
	follow := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"follow abort"}, "mode": {corepkg.DeliverAsFollowUp}}))
	_ = follow.Body.Close()

	abort := env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/abort", nil)
	abort.Header.Set("HX-Request", "true")
	resp := env.do(abort)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read abort response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("abort status = %d body = %s", resp.StatusCode, body)
	}
	header := resp.Header.Get("X-Queue-Restored")
	var got corepkg.Queue
	if err := json.Unmarshal([]byte(header), &got); err != nil {
		t.Fatalf("decode abort header %q: %v", header, err)
	}
	if len(got.Steering) != 1 || got.Steering[0] != "steer abort" {
		t.Fatalf("steering = %#v", got.Steering)
	}
	if len(got.FollowUp) != 1 || got.FollowUp[0] != "follow abort" {
		t.Fatalf("follow-up = %#v", got.FollowUp)
	}

	env2 := newLiveEnv(t, testkit.Script{Delay: 2 * time.Second, MessageChunks: []string{"working"}})
	id2 := env2.startRun(liveTaskText)
	waitActivePrompt(t, env2)
	queued := env2.do(env2.form(http.MethodPost, "/runs/"+url.PathEscape(id2)+"/input", url.Values{"text": {"plain abort"}}))
	_ = queued.Body.Close()
	jsonAbort := env2.do(env2.form(http.MethodPost, "/runs/"+url.PathEscape(id2)+"/abort", nil))
	jsonBody, err := io.ReadAll(jsonAbort.Body)
	_ = jsonAbort.Body.Close()
	if err != nil {
		t.Fatalf("read json abort response: %v", err)
	}
	var plain corepkg.Queue
	if err := json.Unmarshal(jsonBody, &plain); err != nil {
		t.Fatalf("decode json abort response %q: %v", jsonBody, err)
	}
	if len(plain.Steering) != 1 || plain.Steering[0] != "plain abort" {
		t.Fatalf("plain abort steering = %#v", plain.Steering)
	}
}

func TestUserMessageAppendsSingleTranscriptLine(t *testing.T) {
	env := newLiveEnv(t, testkit.Script{Delay: 200 * time.Millisecond, MessageChunks: []string{"working"}})
	id := env.startRun(liveTaskText)
	waitActivePrompt(t, env)
	resp := env.do(env.form(http.MethodPost, "/runs/"+url.PathEscape(id)+"/input", url.Values{"text": {"focus on tests"}, "mode": {corepkg.DeliverAsSteer}}))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("steer status = %d", resp.StatusCode)
	}
	rec := env.record(id)
	testkit.WaitFor(t, 10*time.Second, func() bool {
		for _, item := range mustSnapshot(t, rec) {
			if item.Kind == "user" && item.Text == "focus on tests" {
				return true
			}
		}
		return false
	}, "the delivered steer line")
	count := 0
	for _, item := range mustSnapshot(t, rec) {
		if item.Kind == "user" && item.Text == "focus on tests" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("user lines for the steer = %d, want 1", count)
	}
}

var servedFontURLPattern = regexp.MustCompile(`url\(\s*["']?(/static/fonts/[^"')]+)["']?\s*\)`)
var unversionedFontURLPattern = regexp.MustCompile(`url\(\s*["']?/static/fonts/[^"'?)]*\.woff2["']?\s*\)`)

func serveAsset(t *testing.T, a *assets, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	a.handler().ServeHTTP(rec, req)
	return rec
}

func TestAppCSSFontURLsAreVersioned(t *testing.T) {
	source, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildAssets(source)
	if err != nil {
		t.Fatal(err)
	}
	rec := serveAsset(t, a, "/app.css", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("app.css status = %d", rec.Code)
	}
	body := rec.Body.String()
	if match := unversionedFontURLPattern.FindString(body); match != "" {
		t.Fatalf("app.css has unversioned font url: %s", match)
	}
	matches := servedFontURLPattern.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		t.Fatal("app.css references no fonts")
	}
	for _, match := range matches {
		if !strings.Contains(match[1], "?v="+a.version) {
			t.Fatalf("font url %s missing version %s", match[1], a.version)
		}
		target := strings.SplitN(match[1], "?", 2)[0]
		fontRec := serveAsset(t, a, strings.TrimPrefix(target, "/static"), nil)
		if fontRec.Code != http.StatusOK {
			t.Fatalf("font %s status = %d", target, fontRec.Code)
		}
		if ct := fontRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "font/woff2") {
			t.Fatalf("font %s content type = %q", target, ct)
		}
	}
}

func TestAssetCacheHeaders(t *testing.T) {
	a, err := newAssets()
	if err != nil {
		t.Fatal(err)
	}
	versioned := serveAsset(t, a, "/app.css?v="+a.version, nil)
	if got := versioned.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("versioned cache control = %q", got)
	}
	plain := serveAsset(t, a, "/app.css", nil)
	if got := plain.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("unversioned cache control = %q", got)
	}
	wrong := serveAsset(t, a, "/app.css?v=deadbeef", nil)
	if got := wrong.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("wrong version cache control = %q", got)
	}
	etag := versioned.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	notModified := serveAsset(t, a, "/app.css?v="+a.version, map[string]string{"If-None-Match": etag})
	if notModified.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d", notModified.Code)
	}
	missing := serveAsset(t, a, "/fonts", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("directory status = %d", missing.Code)
	}
	unknown := serveAsset(t, a, "/nope.txt", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown status = %d", unknown.Code)
	}
}

func TestAssetVersionCoversSubdirectories(t *testing.T) {
	first := fstest.MapFS{
		"app.css":          &fstest.MapFile{Data: []byte(`@font-face{src:url(/static/fonts/icon.woff2)}`)},
		"fonts/icon.woff2": &fstest.MapFile{Data: []byte("first")},
	}
	second := fstest.MapFS{
		"app.css":          &fstest.MapFile{Data: []byte(`@font-face{src:url(/static/fonts/icon.woff2)}`)},
		"fonts/icon.woff2": &fstest.MapFile{Data: []byte("second")},
	}
	a, err := buildAssets(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := buildAssets(second)
	if err != nil {
		t.Fatal(err)
	}
	if a.version == b.version {
		t.Fatal("version ignores nested file content")
	}
	fontRec := serveAsset(t, a, "/fonts/icon.woff2?v="+a.version, nil)
	if fontRec.Code != http.StatusOK {
		t.Fatalf("nested font status = %d", fontRec.Code)
	}
	if got := fontRec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("nested font cache control = %q", got)
	}
	if fontRec.Body.String() != "first" {
		t.Fatalf("nested font body = %q", fontRec.Body.String())
	}
	cssBody := serveAsset(t, a, "/app.css", nil).Body.String()
	quoted := []byte(`@font-face{src:url("/static/fonts/icon.woff2")}`)
	rewritten := string(versionFontURLs(quoted, "abc123"))
	if !strings.Contains(rewritten, `url("/static/fonts/icon.woff2?v=abc123")`) {
		t.Fatalf("double quoted url not versioned: %s", rewritten)
	}
	if !strings.Contains(cssBody, "/static/fonts/icon.woff2?v="+a.version) {
		t.Fatalf("served css not versioned: %s", cssBody)
	}
}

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

func addOpenRecord(t *testing.T, s *Server, id string) {
	t.Helper()
	ch := make(chan core.Event, 8)
	rec := newRecord(ch, nil, id, core.Task{Text: "stream forever"}, time.Now())
	s.store.add(rec)
	t.Cleanup(func() { close(ch) })
}

func TestStreamReturnsOnShutdown(t *testing.T) {
	s, _, _ := newTestServer(t)
	addOpenRecord(t, s, "run-shutdown")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		s.Shutdown()
		ts.Close()
	})

	resp, err := ts.Client().Get(ts.URL + "/runs/run-shutdown/stream")
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q", got)
	}

	done := make(chan struct{})
	body := make(chan string, 1)
	go func() {
		defer close(done)
		data, _ := io.ReadAll(resp.Body)
		body <- string(data)
	}()
	beforeShutdown := time.NewTimer(250 * time.Millisecond)
	defer beforeShutdown.Stop()
	select {
	case <-done:
		t.Fatal("stream ended before shutdown")
	case <-beforeShutdown.C:
	}

	start := time.Now()
	s.Shutdown()
	afterShutdown := time.NewTimer(2 * time.Second)
	defer afterShutdown.Stop()
	select {
	case <-done:
	case <-afterShutdown.C:
		t.Fatal("stream did not return after shutdown")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stream returned after %s", elapsed)
	}
	if data := <-body; strings.Contains(data, "event: end") {
		t.Fatalf("shutdown stream wrote an end event: %q", data)
	}
}

func TestHTTPServerShutdownWithOpenStream(t *testing.T) {
	s, _, _ := newTestServer(t)
	addOpenRecord(t, s, "run-http-shutdown")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	httpServer := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	httpServer.RegisterOnShutdown(s.Shutdown)
	t.Cleanup(func() {
		s.Shutdown()
		_ = httpServer.Close()
	})
	go func() {
		_ = httpServer.Serve(listener)
	}()

	resp, err := http.Get("http://" + listener.Addr().String() + "/runs/run-http-shutdown/stream")
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	beforeShutdown := time.NewTimer(250 * time.Millisecond)
	defer beforeShutdown.Stop()
	select {
	case <-done:
		t.Fatal("stream ended before shutdown")
	case <-beforeShutdown.C:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := httpServer.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown after %s: %v", time.Since(start), err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Shutdown took %s", elapsed)
	}
	afterShutdown := time.NewTimer(2 * time.Second)
	defer afterShutdown.Stop()
	select {
	case <-done:
	case <-afterShutdown.C:
		t.Fatal("client stream did not finish after shutdown")
	}
}

func TestParseLastEventID(t *testing.T) {
	cases := []struct {
		name   string
		value  string
		seq    uint64
		n      int
		wantOK bool
	}{
		{name: "valid", value: "42.7", seq: 42, n: 7, wantOK: true},
		{name: "trimmed", value: " 3.0 ", seq: 3, n: 0, wantOK: true},
		{name: "empty", value: ""},
		{name: "missing index", value: "42"},
		{name: "non numeric seq", value: "x.1"},
		{name: "negative index", value: "1.-1"},
		{name: "extra dot", value: "1.2.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq, n, ok := parseLastEventID(tc.value)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if seq != tc.seq || n != tc.n {
				t.Fatalf("parseLastEventID(%q) = %d, %d want %d, %d", tc.value, seq, n, tc.seq, tc.n)
			}
		})
	}
}

func TestStreamCursorPrefersLastEventID(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/runs/a/stream?seq=12&n=3", nil)
	if seq, n := streamCursor(r); seq != 12 || n != 3 {
		t.Fatalf("query cursor = %d, %d want 12, 3", seq, n)
	}
	r.Header.Set("Last-Event-ID", "40.9")
	if seq, n := streamCursor(r); seq != 40 || n != 9 {
		t.Fatalf("resumed cursor = %d, %d want 40, 9", seq, n)
	}
	r.Header.Set("Last-Event-ID", "bogus")
	if seq, n := streamCursor(r); seq != 12 || n != 3 {
		t.Fatalf("invalid header cursor = %d, %d want 12, 3", seq, n)
	}
}

func TestWriteSSEIncludesID(t *testing.T) {
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeSSE(recorder, controller, "item", "5.2", "<div>\nline</div>"); err != nil {
		t.Fatalf("writeSSE() error = %v", err)
	}
	body := recorder.Body.String()
	for _, want := range []string{"event: item\n", "id: 5.2\n", "data: <div>\n", "data: line</div>\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %q missing %q", body, want)
		}
	}
}

func TestWriteHeartbeatIsComment(t *testing.T) {
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeHeartbeat(recorder, controller); err != nil {
		t.Fatalf("writeHeartbeat() error = %v", err)
	}
	if got := recorder.Body.String(); got != ": ping\n\n" {
		t.Fatalf("heartbeat = %q", got)
	}
}

func TestEventIDRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeSSE(&buf, controller, "status", eventID(7, 11), "ok"); err != nil {
		t.Fatalf("writeSSE() error = %v", err)
	}
	seq, n, ok := parseLastEventID("7.11")
	if !ok || seq != 7 || n != 11 {
		t.Fatalf("round trip = %d, %d, %v", seq, n, ok)
	}
}

func TestDemoServer(t *testing.T) {
	addr := strings.TrimSpace(os.Getenv("ENDMIN_WEBUI_DEMO_ADDR"))
	if addr == "" {
		t.Skip("set ENDMIN_WEBUI_DEMO_ADDR to run the webui demo server")
	}

	dir := t.TempDir()
	repo := testkit.GitRepo(t)
	logger := slog.New(slog.DiscardHandler)
	starter := testkit.NewACPHost()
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
	seed := func(text string, script testkit.Script, usage usageTotals, failed bool) string {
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

	seed("Refactor the SSE resume path so reconnects replay the pending item buffer", testkit.Script{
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

	seed("Add decode coverage for permission, check and policy events", testkit.Script{
		Delay:         20 * time.Millisecond,
		MessageChunks: []string{"Covered the remaining decode paths with table tests."},
		ToolCalls: []acp.ToolCall{
			demoEditCall("call-seed-diff", "internal/webui/decode_test.go",
				"func TestDecodeEvent(t *testing.T) {\n\tcases := []struct{ name string }{}\n",
				"func TestDecodeEvent(t *testing.T) {\n\tcases := []struct{ name string }{\n\t\t{name: \"permission\"},\n\t\t{name: \"check\"},\n\t}\n"),
		},
	}, usageTotals{Used: 31044, Size: 131072, Prompt: 990, Completion: 210}, false)

	seed("Verify the templ regeneration stays clean in CI", testkit.Script{
		Delay:         20 * time.Millisecond,
		MessageChunks: []string{"The generated templates diverged; the check failed."},
		ToolCalls: []acp.ToolCall{
			demoExecCall("call-seed-fail", "go tool templ generate -path internal/webui/views && git diff --exit-code",
				"internal/webui/views/workspace_templ.go: modified\nexit status 1"),
		},
	}, usageTotals{Used: 12003, Size: 131072, Prompt: 300, Completion: 80}, true)

	liveScript := testkit.Script{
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
	defer func() { _ = resp.Body.Close() }()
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
	defer func() { _ = resp.Body.Close() }()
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
			OldText: new(oldText),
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
