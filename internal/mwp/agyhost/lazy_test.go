package agyhost_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mcp"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/agyhost"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/engine"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

var toolOrder = []string{"mwp_start", "mwp_control", "mwp_handoff", "agy_worker", "implement_worker"}

type fakeRoots struct {
	mu       sync.Mutex
	roots    []string
	err      error
	calls    int
	deadline time.Duration
}

func (f *fakeRoots) Roots(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if deadline, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(deadline)
	} else {
		f.deadline = 0
	}
	return f.roots, f.err
}

func (f *fakeRoots) set(err error, roots ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roots = roots
	f.err = err
}

func (f *fakeRoots) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeRoots) remaining() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deadline
}

func toolNames(tools []mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestNewEngineDefaultsHome(t *testing.T) {
	f := newFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	opts := f.options(f.repo)
	opts.Home = ""
	host, err := agyhost.NewEngine(f.ctx, opts)
	must(t, err)
	if got := host.PiAgentDir(); got != filepath.Join(home, ".pi", "agent") {
		t.Fatalf("PiAgentDir = %q, want the user home", got)
	}
	opts.Home = f.stateDir
	host, err = agyhost.NewEngine(f.ctx, opts)
	must(t, err)
	if got := host.PiAgentDir(); got != filepath.Join(f.stateDir, ".pi", "agent") {
		t.Fatalf("PiAgentDir = %q, want the explicit home", got)
	}
}

func TestLazyHandlerToolsNeedNoWorkspace(t *testing.T) {
	f := newFixture(t)
	roots := &fakeRoots{err: errors.New("must not be asked")}
	l := agyhost.NewLazyHandler(f.options(t.TempDir()), roots)
	tools := l.Tools()
	if !slices.Equal(toolNames(tools), toolOrder) || len(tools) != 5 || tools[0].Description != workflow.ToolMWPStartDesc {
		t.Fatalf("tools = %+v", tools)
	}
	tools[0].Name = "changed"
	if l.Tools()[0].Name != "mwp_start" {
		t.Fatal("Tools must return a copy")
	}
	if l.Host() != nil || l.Workspace() != "" || roots.count() != 0 {
		t.Fatalf("host = %v workspace = %q roots calls = %d, want nothing resolved", l.Host(), l.Workspace(), roots.count())
	}
	entries, err := os.ReadDir(f.stateDir)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != "workflows" {
		t.Fatalf("state dir = %v, want only the copied workflows", entries)
	}
	if f.log.String() != "" {
		t.Fatalf("a clean start must not log: %q", f.log.String())
	}
	var _ mcp.Handler = l
	var _ mcp.RootsChangedHandler = l
}

func TestLazyHandlerBuildsFromClientRootsOnFirstCall(t *testing.T) {
	f := newFixture(t)
	roots := &fakeRoots{roots: []string{filepath.Join(f.repo, "nested"), "/elsewhere"}}
	l := agyhost.NewLazyHandler(f.options(t.TempDir()), roots)
	text, isError := f.call(l, "mwp_start", taskJSON(startPrompt))
	if isError {
		t.Fatalf("mwp_start failed: %s", text)
	}
	id := f.runID()
	want := "Opening a fresh Research session when this turn settles." + instructionsSep + f.kickoff(id, workflow.StageResearch)
	if text != want {
		t.Fatalf("mwp_start text = %q\nwant %q", text, want)
	}
	if roots.count() != 1 {
		t.Fatalf("roots calls = %d, want one resolution", roots.count())
	}
	if remaining := roots.remaining(); remaining <= 0 || remaining > agyhost.RootsTimeout {
		t.Fatalf("roots deadline = %v, want within %v", remaining, agyhost.RootsTimeout)
	}
	if l.Workspace() != f.repo || l.Host() == nil {
		t.Fatalf("workspace = %q host = %v", l.Workspace(), l.Host())
	}
	f.expectFile(filepath.Join(f.store.RunDir(id), "cwd.txt"), f.repo)
	host := l.Host()
	f.expectStatus(host, "MWP "+id+": Research")
	f.expectActive(host, "read", "agy_worker", "mwp_handoff", "mwp_control")
	if host.SessionPath() != filepath.Join(f.stateDir, "sessions", agyhost.SessionKey(f.repo)+".json") {
		t.Fatalf("session path = %s", host.SessionPath())
	}
	if !slices.Equal(f.saved(host).Active, []string{"read", "agy_worker", "mwp_handoff", "mwp_control"}) {
		t.Fatalf("the lazy host must persist its session like an eager one")
	}

	text, isError = f.call(l, "mwp_control", `{"action":"pause"}`)
	if isError || text != replyPausing("Research") {
		t.Fatalf("pause = %q (%v)", text, isError)
	}
	if roots.count() != 1 || l.Host() != host {
		t.Fatalf("an unchanged workspace must reuse the host: roots calls = %d", roots.count())
	}
	text, isError = f.call(l, "mwp_start", taskJSON("Another"))
	if !isError || text != workflow.ErrPreExecuteToolBlocked {
		t.Fatalf("gating must hold on the lazy host: %q (%v)", text, isError)
	}
	if f.log.String() != "" {
		t.Fatalf("log = %q", f.log.String())
	}
}

func TestLazyHandlerRebuildsWhenRootChanges(t *testing.T) {
	f := newFixture(t)
	other := initRepo(t)
	f.roots[other] = other
	roots := &fakeRoots{roots: []string{f.repo}}
	l := agyhost.NewLazyHandler(f.options(t.TempDir()), roots)
	if _, isError := f.call(l, "mwp_start", taskJSON(startPrompt)); isError {
		t.Fatal("mwp_start failed")
	}
	id := f.runID()
	first := l.Host()

	l.RootsChanged()
	roots.set(nil, f.repo)
	text, isError := f.call(l, "mwp_control", `{"action":"pause"}`)
	if isError || text != replyPausing("Research") || l.Host() != first || roots.count() != 2 {
		t.Fatalf("the same root must keep the host: %q (%v) host changed = %v roots calls = %d", text, isError, l.Host() != first, roots.count())
	}

	l.RootsChanged()
	roots.set(nil, other)
	text, isError = f.call(l, "mwp_control", `{"action":"pause"}`)
	if !isError || text != engine.ErrNoActiveStage {
		t.Fatalf("the other workspace has no stage: %q (%v)", text, isError)
	}
	second := l.Host()
	if second == first || l.Workspace() != other || roots.count() != 3 || len(second.Statuses()) != 0 {
		t.Fatalf("a changed root must rebuild: roots calls = %d workspace = %q statuses = %+v", roots.count(), l.Workspace(), second.Statuses())
	}
	if second.SessionPath() != filepath.Join(f.stateDir, "sessions", agyhost.SessionKey(other)+".json") {
		t.Fatalf("session path = %s", second.SessionPath())
	}
	if _, err := os.Stat(first.SessionPath()); err != nil {
		t.Fatalf("the first workspace keeps its session file: %v", err)
	}
	if first.SessionPath() == second.SessionPath() {
		t.Fatal("workspaces must not share a session file")
	}

	l.RootsChanged()
	roots.set(nil, f.repo)
	text, isError = f.call(l, "mwp_start", taskJSON("Another"))
	if !isError || text != workflow.ErrPreExecuteToolBlocked {
		t.Fatalf("returning to the first workspace must restore its live stage: %q (%v)", text, isError)
	}
	third := l.Host()
	if third == first || third == second || l.Workspace() != f.repo || roots.count() != 4 || third.SessionPath() != first.SessionPath() {
		t.Fatalf("returning must rebuild again: roots calls = %d workspace = %q session = %s", roots.count(), l.Workspace(), third.SessionPath())
	}
	f.expectStatus(third, "MWP "+id+": Research")
	f.expectActive(third, "read", "agy_worker", "mwp_handoff", "mwp_control")

	text, isError = f.call(l, "mwp_control", `{"action":"pause"}`)
	if isError || text != replyPausing("Research") || roots.count() != 4 {
		t.Fatalf("without a change notification nothing is resolved again: %q (%v) roots calls = %d", text, isError, roots.count())
	}
	if runs := f.runIDs(); len(runs) != 1 {
		t.Fatalf("runs = %v, want only the first workspace's run", runs)
	}
}

func TestLazyHandlerWorkspaceEnvWins(t *testing.T) {
	f := newFixture(t)
	other := initRepo(t)
	f.roots[other] = other
	roots := &fakeRoots{err: errors.New("must not be asked")}
	opts := f.options(t.TempDir())
	values := map[string]string{agyhost.WorkspaceEnv: other}
	opts.Getenv = func(key string) string { return values[key] }
	l := agyhost.NewLazyHandler(opts, roots)
	if _, isError := f.call(l, "mwp_start", taskJSON(startPrompt)); isError {
		t.Fatal("mwp_start failed")
	}
	if l.Workspace() != other || roots.count() != 0 || l.Host().SessionPath() != filepath.Join(f.stateDir, "sessions", agyhost.SessionKey(other)+".json") {
		t.Fatalf("workspace = %q roots calls = %d session = %s", l.Workspace(), roots.count(), l.Host().SessionPath())
	}
	f.expectFile(filepath.Join(f.store.RunDir(f.runID()), "cwd.txt"), other)

	values[agyhost.WorkspaceEnv] = "  "
	l.RootsChanged()
	roots.set(nil, f.repo)
	if _, isError := f.call(l, "mwp_control", `{"action":"pause"}`); !isError {
		t.Fatal("a blank override must be ignored so the other workspace has no stage")
	}
	if roots.count() != 1 || l.Workspace() != f.repo {
		t.Fatalf("roots calls = %d workspace = %q", roots.count(), l.Workspace())
	}

	base := t.TempDir()
	opts.Cwd = base
	values[agyhost.WorkspaceEnv] = "sub" + string(filepath.Separator) + "dir"
	l = agyhost.NewLazyHandler(opts, roots)
	want := filepath.Join(base, "sub", "dir")
	before := f.runIDs()
	if _, isError := f.call(l, "mwp_start", taskJSON(startPrompt)); isError {
		t.Fatal("mwp_start failed")
	}
	if l.Workspace() != want || roots.count() != 1 {
		t.Fatalf("relative override = %q, want %q", l.Workspace(), want)
	}
	f.expectFile(filepath.Join(f.store.RunDir(f.newRun(before)), "cwd.txt"), want)
}

func TestLazyHandlerFallsBackToCwdWhenRootsUnavailable(t *testing.T) {
	cases := map[string]struct {
		roots func() *fakeRoots
		log   string
	}{
		"error": {roots: func() *fakeRoots { return &fakeRoots{err: errors.New("roots disabled by policy")} }, log: "snry-mwp: workspace: roots disabled by policy; using %s\n"},
		"empty": {roots: func() *fakeRoots { return &fakeRoots{} }, log: "snry-mwp: workspace: client reported no roots; using %s\n"},
		"none":  {log: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			var source agyhost.RootsSource
			if tc.roots != nil {
				source = tc.roots()
			}
			l := agyhost.NewLazyHandler(f.options(f.repo), source)
			text, isError := f.call(l, "mwp_start", taskJSON(startPrompt))
			if isError || !strings.Contains(text, "MWP Research (run-") {
				t.Fatalf("mwp_start = %q (%v)", text, isError)
			}
			want := tc.log
			if want != "" {
				want = fmt.Sprintf(want, f.repo)
			}
			if l.Workspace() != f.repo || f.log.String() != want {
				t.Fatalf("workspace = %q log = %q, want %q", l.Workspace(), f.log.String(), want)
			}
			f.expectFile(filepath.Join(f.store.RunDir(f.runID()), "cwd.txt"), f.repo)
		})
	}
}

func killRepoRootProbe(route func(workertest.Call) (worker.Result, error)) func(workertest.Call) (worker.Result, error) {
	return func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" && slices.Equal(call.Args, []string{"rev-parse", "--show-toplevel"}) {
			return worker.Result{Code: 1, Killed: true}, nil
		}
		return route(call)
	}
}

func TestLazyHandlerLogsRepoRootLookupFailure(t *testing.T) {
	f := newFixture(t)
	f.runner.Handler = killRepoRootProbe(f.runner.Handler)
	l := agyhost.NewLazyHandler(f.options(f.repo), &fakeRoots{roots: []string{f.repo}})
	text, isError := f.call(l, "mwp_start", taskJSON(startPrompt))
	if isError || !strings.Contains(text, "MWP Research (run-") {
		t.Fatalf("mwp_start = %q (%v)", text, isError)
	}
	want := fmt.Sprintf("snry-mwp: workspace: %s; using %s as the repo root\n", agyhost.RepoRootUnfinishedErr, f.repo)
	session := filepath.Join(f.stateDir, "sessions", agyhost.SessionKey(f.repo)+".json")
	if l.Workspace() != f.repo || f.log.String() != want || l.Host().SessionPath() != session {
		t.Fatalf("workspace = %q log = %q session = %s, want log %q and session %s", l.Workspace(), f.log.String(), l.Host().SessionPath(), want, session)
	}
}

func TestLazyHandlerReturnsContextErrorWhenRepoRootLookupIsCancelled(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	route := f.runner.Handler
	f.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name == "git" {
			cancel()
			return worker.Result{Code: 1, Killed: true}, nil
		}
		return route(call)
	}
	l := agyhost.NewLazyHandler(f.options(f.repo), &fakeRoots{roots: []string{f.repo}})
	_, err := l.Call(ctx, "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
	if !errors.Is(err, context.Canceled) || l.Host() != nil {
		t.Fatalf("err = %v host = %v", err, l.Host())
	}
}

func TestLazyHandlerHonoursCancelledContext(t *testing.T) {
	f := newFixture(t)
	roots := &fakeRoots{roots: []string{f.repo}}
	l := agyhost.NewLazyHandler(f.options(f.repo), roots)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, err := l.Call(ctx, "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
	if !errors.Is(err, context.Canceled) || l.Host() != nil {
		t.Fatalf("err = %v host = %v", err, l.Host())
	}
	roots.err = context.DeadlineExceeded
	_, err = l.Call(f.ctx, "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
	must(t, err)
	if l.Host() == nil {
		t.Fatal("a roots timeout must fall back to the cwd, not fail the call")
	}
}

func TestLazyHandlerReportsBuildFailures(t *testing.T) {
	values := map[string]string{}
	l := agyhost.NewLazyHandler(agyhost.Options{Getenv: func(key string) string { return values[key] }}, nil)
	if !slices.Equal(toolNames(l.Tools()), toolOrder) {
		t.Fatalf("tools = %q", toolNames(l.Tools()))
	}
	_, err := l.Call(context.Background(), "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
	if !errors.Is(err, agyhost.ErrNoStateDir) || l.Host() != nil {
		t.Fatalf("err = %v host = %v", err, l.Host())
	}

	f := newFixture(t)
	must(t, os.WriteFile(filepath.Join(f.stateDir, modelconfig.FileName), []byte(`{"scouts": "nope"}`), 0o600))
	l = agyhost.NewLazyHandler(f.options(f.repo), &fakeRoots{roots: []string{f.repo}})
	if !slices.Equal(toolNames(l.Tools()), toolOrder) || !strings.HasPrefix(f.log.String(), "snry-mwp: workspace: mwp-models.json: ") {
		t.Fatalf("tools = %q log = %q", toolNames(l.Tools()), f.log.String())
	}
	_, err = l.Call(f.ctx, "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
	if err == nil || !strings.Contains(err.Error(), modelconfig.FileName) || l.Host() != nil {
		t.Fatalf("err = %v host = %v", err, l.Host())
	}
}

type blockingRoots struct {
	*fakeRoots
	started chan struct{}
	release chan struct{}
}

func (b *blockingRoots) Roots(ctx context.Context) ([]string, error) {
	b.started <- struct{}{}
	<-b.release
	return b.fakeRoots.Roots(ctx)
}

func TestLazyHandlerRootsChangedDuringBuild(t *testing.T) {
	f := newFixture(t)
	blocking := &blockingRoots{fakeRoots: &fakeRoots{roots: []string{f.repo}}, started: make(chan struct{}, 1), release: make(chan struct{})}
	l := agyhost.NewLazyHandler(f.options(t.TempDir()), blocking)
	done := make(chan error, 1)
	go func() {
		_, err := l.Call(f.ctx, "mwp_start", json.RawMessage(taskJSON(startPrompt)), nil)
		done <- err
	}()
	<-blocking.started
	changed := make(chan struct{})
	go func() {
		l.RootsChanged()
		close(changed)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-changed:
	case <-timer.C:
		t.Fatal("RootsChanged must not wait for the build")
	}
	close(blocking.release)
	if err := <-done; err != nil {
		t.Fatalf("first call: %v", err)
	}
	first := l.Host()
	if first == nil || l.Workspace() != f.repo {
		t.Fatalf("workspace = %q host = %v", l.Workspace(), first)
	}
	if _, isError := f.call(l, "mwp_control", `{"action":"pause"}`); isError {
		t.Fatal("a change during the build must leave the handler stale, so the next call resolves again")
	}
	if blocking.count() != 2 || l.Host() != first {
		t.Fatalf("roots calls = %d, want a second resolution that keeps the host", blocking.count())
	}
	if _, isError := f.call(l, "mwp_control", `{"action":"pause"}`); isError || blocking.count() != 2 {
		t.Fatalf("a synced handler must not resolve again: roots calls = %d", blocking.count())
	}
}

type wireReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *mcp.Error      `json:"error"`
}

func TestLazyHandlerServesMCP(t *testing.T) {
	f := newFixture(t)
	l := agyhost.NewLazyHandler(f.options(t.TempDir()), nil)
	inr, inw := io.Pipe()
	outr, outw := io.Pipe()
	t.Cleanup(func() { inr.Close(); inw.Close(); outr.Close(); outw.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- mcp.Serve(ctx, inr, outw, l, mcp.ServerInfo{Name: "snry-mwp", Version: "t"}) }()
	reader := bufio.NewReader(outr)
	send := func(text string) {
		t.Helper()
		if _, err := fmt.Fprintln(inw, text); err != nil {
			t.Fatalf("write request: %v", err)
		}
	}
	next := func(id string) wireReply {
		t.Helper()
		text, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read reply: %v", err)
		}
		var r wireReply
		must(t, json.Unmarshal([]byte(text), &r))
		if string(r.ID) != id || r.JSONRPC != "2.0" {
			t.Fatalf("reply = %s, want id %s", text, id)
		}
		return r
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`)
	if r := next("1"); r.Error == nil || r.Error.Code != mcp.CodeMethodNotFound {
		t.Fatalf("discover = %+v, want -32601", r)
	}
	send(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"roots":{"listChanged":true}},"clientInfo":{"name":"agy","version":"0"}}}`)
	if r := next("2"); r.Error != nil || !strings.Contains(string(r.Result), `"protocolVersion":"2025-11-25"`) {
		t.Fatalf("initialize = %+v", r)
	}
	if l.Host() != nil {
		t.Fatal("initialize must not build the host")
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if r := next("3"); r.Error != nil || !strings.HasPrefix(string(r.Result), `{"tools":[{"name":"mwp_start"`) || !strings.Contains(string(r.Result), `"name":"implement_worker"`) {
		t.Fatalf("tools = %s", r.Result)
	}
	if l.Host() != nil {
		t.Fatal("tools/list must not build the host")
	}
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"mwp_start","arguments":{"task":` + strconv.Quote(startPrompt) + `}}}`)
	if r := next(`"srv-1"`); r.Method != "roots/list" || r.Result != nil || r.Error != nil {
		t.Fatalf("expected the roots request first: %+v", r)
	}
	if l.Host() != nil {
		t.Fatal("the host must wait for the client's roots")
	}
	send(`{"jsonrpc":"2.0","id":"srv-1","result":{"roots":[{"uri":"` + (&url.URL{Scheme: "file", Path: f.repo}).String() + `"}]}}`)
	r := next("4")
	want := "Opening a fresh Research session when this turn settles." + instructionsSep + f.kickoff(f.runID(), workflow.StageResearch)
	var got struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if r.Error != nil || json.Unmarshal(r.Result, &got) != nil || got.IsError || len(got.Content) != 1 || got.Content[0].Text != want {
		t.Fatalf("mwp_start = %+v %s\nwant %q", r, r.Result, want)
	}
	if l.Workspace() != f.repo {
		t.Fatalf("workspace = %q", l.Workspace())
	}
	send(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)
	send(`{"jsonrpc":"2.0","id":5,"method":"ping"}`)
	if r := next("5"); string(r.Result) != "{}" {
		t.Fatalf("ping = %+v", r)
	}
	cancel()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve err = %v", err)
		}
	case <-timer.C:
		t.Fatal("Serve did not return after cancel")
	}
}
