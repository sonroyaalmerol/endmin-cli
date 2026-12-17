package daemon_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type env struct {
	server  *daemon.Server
	core    *core.Core
	store   *settings.Store
	ctx     context.Context
	cancel  context.CancelFunc
	dir     string
	starter *testkit.ACPHost
	viewers *preview.Viewers

	mu    sync.Mutex
	conns []net.Conn
	// delay is how long each write takes to reach the other side.
	delay   time.Duration
	stopped atomic.Bool
}

func newEnv(t *testing.T, script testkit.Script) *env {
	t.Helper()
	agentDir := t.TempDir()
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	starter := testkit.NewACPHost()
	starter.SetScript(script)
	e := &env{store: store, dir: agentDir, starter: starter, viewers: preview.NewViewers()}
	e.boot(t)
	t.Cleanup(e.shutdown)
	return e
}

// boot starts a daemon on the env's agent directory, as a process does.
func (e *env) boot(t *testing.T) {
	t.Helper()
	c, err := core.New(core.WithAgentDir(e.dir), core.WithStarter(e.starter.Starter()), core.WithSettings(e.store), core.WithRunStore(),
		core.WithLogger(slog.New(slog.DiscardHandler)), core.WithCancelGrace(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	server := daemon.New(daemon.Options{
		Core:      c,
		Settings:  e.store,
		Config:    settings.NewConfigService(e.store, e.dir, t.TempDir(), nil),
		Sessions:  &settings.SessionStore{Dir: filepath.Join(e.dir, "sessions")},
		AgentDir:  e.dir,
		Poll:      50 * time.Millisecond,
		ReapEvery: 50 * time.Millisecond,
		Stop:      func() { e.stopped.Store(true) },
		Viewers:   e.viewers,
	})
	e.mu.Lock()
	e.core, e.server, e.ctx, e.cancel = c, server, ctx, cancel
	e.mu.Unlock()
}

// shutdown ends the daemon as its process ending does: links first, then
// the runs.
func (e *env) shutdown() {
	e.mu.Lock()
	cancel, server, c := e.cancel, e.server, e.core
	e.mu.Unlock()
	cancel()
	e.drop()
	server.Wait()
	_ = c.Close(context.Background())
}

// dial links a frontend to the daemon over a pipe, slowed by e.delay.
func (e *env) dial(context.Context) (net.Conn, error) {
	near, far := net.Pipe()
	e.mu.Lock()
	delay := e.delay
	e.conns = append(e.conns, near)
	e.mu.Unlock()
	if delay > 0 {
		near = slow(near, delay)
	}
	e.mu.Lock()
	server, ctx := e.server, e.ctx
	e.mu.Unlock()
	go server.ServeConn(ctx, far, true)
	return near, nil
}

// drop cuts every link, as a network would.
func (e *env) drop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.conns {
		_ = c.Close()
	}
	e.conns = nil
}

func (e *env) client(t *testing.T) *client.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, client.Options{Dial: e.dial, Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// slow delays what is written on conn by delay, as a long link does.
func slow(conn net.Conn, delay time.Duration) net.Conn {
	inner, outer := net.Pipe()
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := inner.Read(buf)
			if err != nil {
				_ = conn.Close()
				return
			}
			chunk := append([]byte(nil), buf[:n]...)
			time.Sleep(delay)
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				_ = inner.Close()
				return
			}
			chunk := append([]byte(nil), buf[:n]...)
			time.Sleep(delay)
			if _, err := inner.Write(chunk); err != nil {
				return
			}
		}
	}()
	return outer
}

func collect(t *testing.T, s interface{ Events() <-chan core.Event }, until string, timeout time.Duration) []core.Event {
	t.Helper()
	var out []core.Event
	deadline := time.After(timeout)
	for {
		select {
		case event, ok := <-s.Events():
			if !ok {
				t.Fatalf("stream ended before %s", until)
			}
			out = append(out, event)
			if event.Type == until {
				return out
			}
		case <-deadline:
			t.Fatalf("no %s within %s; got %d events", until, timeout, len(out))
		}
	}
}

func checkSequence(t *testing.T, events []core.Event) {
	t.Helper()
	var last uint64
	for _, event := range events {
		if event.Seq <= last {
			t.Fatalf("event %s has seq %d after %d", event.Type, event.Seq, last)
		}
		last = event.Seq
	}
}

func TestTwoFrontendsSeeTheSameRun(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	first, second := e.client(t), e.client(t)
	ctx := context.Background()
	if err := second.Watch(ctx, wire.TopicRuns, ""); err != nil {
		t.Fatal(err)
	}
	run, err := first.Start(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	firstEvents := collect(t, run.Subscribe(), "turn_end", 10*time.Second)
	checkSequence(t, firstEvents)
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(second.Runs()) == 1 }, "the run in the other frontend's list")
	if got := second.Runs()[0]; got.RunID != run.ID() || got.Info.Text != "Ship the parser rewrite" {
		t.Fatalf("other frontend's run = %+v", got)
	}
	other, err := second.Attach(ctx, run.ID())
	if err != nil {
		t.Fatal(err)
	}
	secondEvents := collect(t, other.Subscribe(), "turn_end", 10*time.Second)
	checkSequence(t, secondEvents)
	kinds := func(events []core.Event) map[string]bool {
		out := map[string]bool{}
		for _, event := range events {
			out[event.Type] = true
		}
		return out
	}
	for kind := range kinds(firstEvents) {
		if !kinds(secondEvents)[kind] {
			t.Errorf("the frontend that attached late has no %s", kind)
		}
	}
	text := func(events []core.Event) string {
		var out string
		for _, event := range events {
			if piece, ok := wire.ChunkText(event); ok && event.Type == "message_chunk" {
				out += piece
			}
		}
		return out
	}
	if a, b := text(firstEvents), text(secondEvents); a != b || a == "" {
		t.Fatalf("streamed text = %q and %q, want the same", a, b)
	}
	if other.State().RunID != run.ID() {
		t.Fatalf("state = %+v", other.State())
	}
}

func TestALinkThatDropsPicksUpWhereItLeftOff(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 30 * time.Millisecond, MessageChunks: []string{"one ", "two ", "three ", "four ", "five"}})
	c := e.client(t)
	run, err := c.Start(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	stream := run.Subscribe()
	got := collect(t, stream, "turn_start", 10*time.Second)
	e.drop()
	got = append(got, collect(t, stream, "turn_end", 15*time.Second)...)
	checkSequence(t, got)
	var text string
	for _, event := range got {
		if piece, ok := wire.ChunkText(event); ok && event.Type == "message_chunk" {
			text += piece
		}
	}
	if want := "one two three four five"; text != want {
		t.Fatalf("text across the drop = %q, want %q", text, want)
	}
}

func TestReadsNeverWaitOnASlowLink(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	e.delay = 150 * time.Millisecond
	c := e.client(t)
	ctx := context.Background()
	if err := c.Watch(ctx, wire.TopicConfig, ""); err != nil {
		t.Fatal(err)
	}
	run, err := c.Start(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := c.ConfigService()
	start := time.Now()
	for range 100 {
		_ = run.State()
		_ = run.Activity()
		_ = run.Checkpoint()
		if _, err := cfg.Settings(); err != nil {
			t.Fatal(err)
		}
		_, _ = cfg.Chains()
	}
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Fatalf("500 reads took %s over a link with 300ms round trips", took)
	}

	// A write shows at once, before the daemon has it.
	start = time.Now()
	if _, err := cfg.Set("default.effort", "high"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Millisecond {
		t.Fatalf("a write took %s", took)
	}
	if value := settingValue(t, cfg, "default.effort"); value != "high" {
		t.Fatalf("value right after the write = %q, want high", value)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		value, err := e.store.String("default.effort")
		return err == nil && value == "high"
	}, "the daemon to store the write")
}

func settingValue(t *testing.T, cfg interface {
	Settings() ([]settings.Entry, error)
}, key string) string {
	t.Helper()
	entries, err := cfg.Settings()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry.Value
		}
	}
	t.Fatalf("no setting %s", key)
	return ""
}

func TestADaemonOfAnotherReleaseSaysSoAndStillStops(t *testing.T) {
	e := newEnv(t, testkit.Script{})
	nc, err := e.dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nc.Close() }()
	params, err := wire.Marshal(wire.HelloParams{Version: wire.Version + 1, Client: "future"})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := wire.Marshal(wire.Frame{ID: 1, Method: wire.Hello, Params: params})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nc.Write(frame); err != nil {
		t.Fatal(err)
	}
	var reply wire.Frame
	if err := wire.NewDecoder(nc).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error == nil || !errors.Is(reply.Error, wire.ErrVersion) {
		t.Fatalf("reply to a hello of another version = %+v, want ErrVersion", reply.Error)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	once := sync.Once{}
	dialOnce := func(ctx context.Context) (net.Conn, error) {
		var conn net.Conn
		var err error = errors.New("stopped")
		once.Do(func() { conn, err = e.dial(ctx) })
		return conn, err
	}
	if err := client.Stop(ctx, dialOnce); err != nil {
		t.Fatal(err)
	}
	if !e.stopped.Load() {
		t.Fatal("stop without a hello did not stop the daemon")
	}
}

func TestAFloodOverASlowLinkArrivesWhole(t *testing.T) {
	chunks := make([]string, 1500)
	var want strings.Builder
	for i := range chunks {
		chunks[i] = fmt.Sprintf("w%d ", i)
		want.WriteString(chunks[i])
	}
	e := newEnv(t, testkit.Script{MessageChunks: chunks})
	e.delay = 20 * time.Millisecond
	c := e.client(t)
	run, err := c.Start(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, run.Subscribe(), "turn_end", 60*time.Second)
	checkSequence(t, got)
	var text strings.Builder
	for _, event := range got {
		if piece, ok := wire.ChunkText(event); ok && event.Type == "message_chunk" {
			text.WriteString(piece)
		}
	}
	if text.String() != want.String() {
		t.Fatalf("text over a slow link has %d bytes, want %d", text.Len(), want.Len())
	}
}

func TestIdleRunsWithNobodyAttachedCloseAndStaySaved(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	if err := e.store.Set("daemon.idle_close", "1s"); err != nil {
		t.Fatal(err)
	}
	c := e.client(t)
	ctx := context.Background()
	watched, err := c.Start(ctx, core.Task{Text: "Watched", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	alone, err := e.core.StartRun(ctx, core.Task{Text: "Alone", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 15*time.Second, func() bool {
		_, err := e.core.Run(alone.ID())
		return err != nil
	}, "the idle run nobody watches to close")
	if _, err := e.core.Run(watched.ID()); err != nil {
		t.Fatal("the daemon closed a run a frontend is attached to")
	}
	stored, err := e.core.StoredRuns()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, run := range stored {
		found = found || run.ID == alone.ID()
	}
	if !found {
		t.Fatal("the closed run is not saved")
	}
	if err := c.Watch(ctx, wire.TopicSessions, ""); err != nil {
		t.Fatal(err)
	}
	if runs := c.Sessions().Runs; len(runs) != 1 || runs[0].ID != alone.ID() {
		t.Fatalf("saved runs a frontend sees = %+v, want the closed one", runs)
	}
	restored, err := c.Restore(ctx, alone.ID())
	if err != nil {
		t.Fatal(err)
	}
	if restored.State().Info.Text != "Alone" {
		t.Fatalf("restored run = %+v", restored.State())
	}
}

func TestAFrontendFollowsItsRunAcrossADaemonRestart(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"done"}})
	c := e.client(t)
	ctx := context.Background()
	run, err := c.Start(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	stream := run.Subscribe()
	first := collect(t, stream, "turn_end", 10*time.Second)
	e.shutdown()
	e.boot(t)
	var before uint64
	if n := len(first); n > 0 {
		before = first[n-1].Seq
	}
	testkit.WaitFor(t, 15*time.Second, func() bool {
		_, err := e.core.Run(run.ID())
		return err == nil
	}, "the run to go on in the new daemon")
	if err := run.FollowUp(ctx, "and the tests"); err != nil {
		t.Fatal(err)
	}
	after := collect(t, stream, "turn_end", 15*time.Second)
	checkSequence(t, append(first, after...))
	if after[0].Seq <= before {
		t.Fatalf("events after the restart start at %d, after %d", after[0].Seq, before)
	}
}

func TestJSONRPCIsOneMoreFrontend(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	c := e.client(t)
	ctx := context.Background()
	for _, topic := range []string{wire.TopicConfig, wire.TopicRuns} {
		if err := c.Watch(ctx, topic, ""); err != nil {
			t.Fatal(err)
		}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- core.ServeRPCOn(ctx, inR, outW, c.RPC(), core.RPCOptions{Config: c.RPCSettings(), Encode: client.PlainEvent})
		_ = outW.Close()
	}()
	send := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	lines := bufio.NewScanner(outR)
	lines.Buffer(make([]byte, 1<<20), 1<<20)
	next := func(match func(map[string]any) bool) map[string]any {
		t.Helper()
		for lines.Scan() {
			var record map[string]any
			if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
				t.Fatalf("not JSON: %s", lines.Text())
			}
			if match(record) {
				return record
			}
		}
		t.Fatal("the output ended")
		return nil
	}
	send(`{"id":"1","type":"start_run","text":"Ship the parser rewrite","cwd":"` + testkit.GitRepo(t) + `"}`)
	started := next(func(r map[string]any) bool { return r["command"] == "start_run" })
	if started["success"] != true {
		t.Fatalf("start_run = %v", started)
	}
	chunk := next(func(r map[string]any) bool { return r["type"] == "message_chunk" })
	if data, ok := chunk["data"].(map[string]any); !ok || data["content"] == nil {
		t.Fatalf("message_chunk data = %v, want plain JSON", chunk["data"])
	}
	next(func(r map[string]any) bool { return r["type"] == "turn_end" })
	if got := len(e.core.Runs()); got != 1 {
		t.Fatalf("runs in the daemon = %d, want the one JSON-RPC started", got)
	}
	send(`{"id":"2","type":"set_config","key":"default.effort","value":"high"}`)
	set := next(func(r map[string]any) bool { return r["command"] == "set_config" })
	if set["success"] != true {
		t.Fatalf("set_config = %v", set)
	}
	if value, err := e.store.String("default.effort"); err != nil || value != "high" {
		t.Fatalf("stored effort = %q, %v", value, err)
	}
	// What comes after stdin ends is read too, as stdout always is.
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for lines.Scan() {
		}
	}()
	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	defer func() { <-drained }()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestAFrontendOnAnotherMachineIsCompressedAndNotLocal(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- e.server.ServeRemote(e.ctx, ln) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, client.Options{Name: "test", Compress: true, Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if c.Local() {
		t.Fatal("a frontend on another machine was taken for a local one")
	}
	run, err := c.Start(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	checkSequence(t, collect(t, run.Subscribe(), "turn_end", 10*time.Second))
}

func TestWhatAFrontendSaidLastIsHeardWhenItLeaves(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	c := e.client(t)
	ctx := context.Background()
	if err := c.Watch(ctx, wire.TopicConfig, ""); err != nil {
		t.Fatal(err)
	}
	want := ""
	for i := range 40 {
		want = []string{"low", "medium", "high"}[i%3]
		if _, err := c.ConfigService().Set("default.effort", want); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("leaving took %s", took)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		got, err := e.store.String("default.effort")
		return err == nil && got == want
	}, "the last change to arrive")
}

func TestTheDaemonKnowsWhereEachFrontendIs(t *testing.T) {
	for ssh, want := range map[string]preview.Kind{
		"":                                 preview.Local,
		"192.168.1.5 50000 192.168.1.9 22": preview.Direct,
		"203.0.113.5 50000 10.0.0.9 22":    preview.Tailnet,
	} {
		t.Setenv("SSH_CONNECTION", ssh)
		e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
		run, err := e.client(t).Start(t.Context(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.viewers.Of(run.ID()); len(got) != 1 || got[0].Kind != want {
			t.Errorf("SSH_CONNECTION %q: viewers = %+v, want kind %d", ssh, got, want)
		}
	}
}
