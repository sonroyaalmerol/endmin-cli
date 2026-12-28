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
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/rpc"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

type env struct {
	server  *daemon.Server
	screens *app.Screens
	core    *core.Core
	store   *settings.Store
	ctx     context.Context
	cancel  context.CancelFunc
	dir     string
	starter *testkit.ACPHost
	viewers *preview.Viewers
	daemon  app.Daemon

	mu    sync.Mutex
	conns []net.Conn
	// delay is how long each write takes to reach the other side.
	delay   time.Duration
	stopped atomic.Bool
}

func newEnv(t *testing.T, script testkit.Script) *env {
	t.Helper()
	return newEnvWith(t, script, nil)
}

func newEnvWith(t *testing.T, script testkit.Script, d app.Daemon) *env {
	t.Helper()
	agentDir := t.TempDir()
	store, err := settings.Open(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	starter := testkit.NewACPHost()
	starter.SetScript(script)
	e := &env{store: store, dir: agentDir, starter: starter, viewers: preview.NewViewers(), daemon: d}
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
	screens := app.NewScreens(ctx, app.Options{
		Backend: app.CoreBackend(c), Config: settings.NewConfigService(e.store, e.dir, t.TempDir(), nil), Metrics: app.CoreMetrics(c),
		Sessions: &sessions.Store{Dir: filepath.Join(e.dir, "sessions")}, AgentDir: e.dir, Home: t.TempDir(),
		Daemon: e.daemon,
	}, e.viewers)
	server := daemon.New(daemon.Options{
		Core:      c,
		Settings:  e.store,
		Screens:   screens,
		RPC:       rpc.Options{Settings: e.store},
		AgentDir:  e.dir,
		ReapEvery: 50 * time.Millisecond,
		Stop:      func() { e.stopped.Store(true) },
	})
	e.mu.Lock()
	e.core, e.server, e.screens, e.ctx, e.cancel = c, server, screens, ctx, cancel
	e.mu.Unlock()
}

// shutdown ends the daemon as its process ending does: links first, then
// the runs.
func (e *env) shutdown() {
	e.mu.Lock()
	cancel, server, screens, c := e.cancel, e.server, e.screens, e.core
	e.mu.Unlock()
	cancel()
	e.drop()
	server.Wait()
	screens.Close()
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

// page is a frontend that keeps the screen without drawing it.
type page struct {
	t      *testing.T
	screen *client.Screen
	*view.Screen
}

func (e *env) page(t *testing.T, c *client.Client, begin view.Begin) *page {
	t.Helper()
	if begin.Cwd == "" {
		begin.Cwd = testkit.GitRepo(t)
	}
	return &page{t: t, screen: c.Screen(begin), Screen: view.NewScreen()}
}

func (p *page) until(what string, wait time.Duration, ok func() bool) {
	p.t.Helper()
	deadline := time.After(wait)
	for {
		for _, patch := range p.screen.Patches() {
			p.Apply(patch)
		}
		if ok() {
			return
		}
		select {
		case <-p.screen.Wake():
		case <-deadline:
			p.t.Fatalf("timed out waiting for %s; the conversation is %+v", what, p.Slots[view.Log])
		}
	}
}

func (p *page) say(text string) { p.screen.Do(view.Event{Do: view.Send, Value: text}) }

func (p *page) count(kind view.Kind, text string) int {
	n := 0
	for _, node := range p.Slots[view.Log] {
		if node.Kind == kind && strings.Contains(node.Text, text) {
			n++
		}
	}
	return n
}

func (p *page) has(kind view.Kind, text string) func() bool {
	return func() bool { return p.count(kind, text) > 0 }
}

func (e *env) runs() []*core.Run {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.core.Runs()
}

func TestEachFrontendHasItsOwnScreen(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	folder := testkit.GitRepo(t)
	one, two := e.page(t, e.client(t), view.Begin{Cwd: folder}), e.page(t, e.client(t), view.Begin{Cwd: folder})
	one.say("Ship the parser rewrite")
	one.screen.Do(view.Event{Do: "/effort"})
	one.until("the answer", 10*time.Second, one.has(view.Markdown, "Looking"))
	one.until("the dialog", 10*time.Second, func() bool { return len(one.Slots[view.Dialog]) == 1 })
	two.until("the composer", 10*time.Second, func() bool { return len(two.Slots[view.Write]) == 1 })
	if len(two.Slots[view.Log]) != 0 || len(two.Slots[view.Dialog]) != 0 {
		t.Fatalf("what one frontend does shows in the other: %+v %+v", two.Slots[view.Log], two.Slots[view.Dialog])
	}
	// They meet only where the user opens the same run.
	two.screen.Do(view.Event{Do: "/resume"})
	two.until("the runs", 10*time.Second, func() bool { return len(two.Slots[view.Dialog]) == 1 })
	list := two.Slots[view.Dialog][0]
	two.screen.Do(view.Event{Do: list.Do, Value: list.Options[0].ID})
	two.until("the run", 10*time.Second, two.has(view.Markdown, "Looking"))
	if len(two.Slots[view.Dialog]) != 0 {
		t.Error("a dialog of the other frontend came along")
	}
}

func TestALinkThatDropsPicksUpWhereItLeftOff(t *testing.T) {
	chunks := make([]string, 200)
	var want strings.Builder
	for i := range chunks {
		chunks[i] = fmt.Sprintf("w%d ", i)
		want.WriteString(chunks[i])
	}
	e := newEnv(t, testkit.Script{Delay: 3 * time.Millisecond, MessageChunks: chunks})
	p := e.page(t, e.client(t), view.Begin{})
	p.say("Ship the parser rewrite")
	for i := range 5 {
		p.until("more of the answer", 10*time.Second, p.has(view.Markdown, fmt.Sprintf("w%d ", i*30)))
		e.drop()
		// What is done without a link is not lost, nor done twice.
		p.screen.Do(view.Event{Do: "/name", Value: fmt.Sprint("name ", i)})
	}
	// A name taken meanwhile splits the answer, so its parts are joined.
	p.until("all of the answer", 20*time.Second, func() bool {
		var got strings.Builder
		for _, node := range p.Slots[view.Log] {
			if node.Kind == view.Markdown {
				got.WriteString(node.Text)
			}
		}
		return got.String() == want.String()
	})
	p.until("the names", 10*time.Second, p.has(view.Notice, "name 4"))
	for i := range 5 {
		if n := p.count(view.Notice, fmt.Sprint("named the session: name ", i)); n != 1 {
			t.Errorf("name %d was taken %d times", i, n)
		}
	}
	if n := p.count(view.Message, "Ship the parser rewrite"); n != 1 {
		t.Errorf("the message shows %d times", n)
	}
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
	p := e.page(t, e.client(t), view.Begin{})
	p.say("Ship the parser rewrite")
	p.until("all of it", 60*time.Second, p.has(view.Markdown, want.String()))
}

func TestIdleRunsWithNobodyAttachedCloseAndStaySaved(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
	if err := e.store.Set("daemon.idle_close", "1s"); err != nil {
		t.Fatal(err)
	}
	p := e.page(t, e.client(t), view.Begin{})
	p.say("Watched")
	p.until("the run", 10*time.Second, func() bool { return len(e.runs()) == 1 })
	watched := e.runs()[0]
	folder := testkit.GitRepo(t)
	alone, err := e.core.StartRun(context.Background(), core.Task{Text: "Alone", Cwd: folder})
	if err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 15*time.Second, func() bool {
		_, err := e.core.Run(alone.ID())
		return err != nil
	}, "the idle run nobody watches to close")
	if _, err := e.core.Run(watched.ID()); err != nil {
		t.Fatal("the daemon closed a run on somebody's screen")
	}
	// It stays saved, for whoever continues in its folder.
	again := e.page(t, e.client(t), view.Begin{Cwd: folder, Continue: true})
	again.until("the saved run", 10*time.Second, again.has(view.Message, "Alone"))
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, err := e.core.Run(alone.ID())
		return err == nil
	}, "the run to go on")
}

func TestAFrontendFollowsItsRunAcrossADaemonRestart(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"done"}})
	p := e.page(t, e.client(t), view.Begin{})
	p.say("Ship the parser rewrite")
	p.until("the answer", 10*time.Second, p.has(view.Markdown, "done"))
	p.until("the work to end", 10*time.Second, func() bool { return len(p.Slots[view.Doing]) == 0 })
	run := e.runs()[0].ID()
	e.shutdown()
	// Said while there is no daemon at all.
	p.say("and the tests")
	e.boot(t)
	p.until("what was said meanwhile", 20*time.Second, p.has(view.Message, "and the tests"))
	p.until("the conversation from before", 10*time.Second, p.has(view.Message, "Ship the parser rewrite"))
	if runs := e.runs(); len(runs) != 1 || runs[0].ID() != run {
		t.Fatalf("the new daemon has %d runs", len(runs))
	}
}

func TestJSONRPCIsOneMoreFrontend(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	c := e.client(t)
	ctx := context.Background()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- c.RPC(ctx, inR, outW, "")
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
	cwd, err := json.Marshal(testkit.GitRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	send(`{"id":"1","type":"start_run","text":"Ship the parser rewrite","cwd":` + string(cwd) + `}`)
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

// remoteClient links a frontend to the daemon over TCP, as another machine does.
func (e *env) remoteClient(t *testing.T, name string) *client.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- e.server.ServeRemote(e.ctx, ln) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, client.Options{Name: name, Compress: true, Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestAFrontendOnAnotherMachineIsCompressedAndNotLocal(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := e.remoteClient(t, "test")
	if c.Local() {
		t.Fatal("a frontend on another machine was taken for a local one")
	}
	if _, err := c.GitCredential(ctx, "github.com", ""); err == nil {
		t.Error("a frontend on another machine gets git's password")
	}
	p := e.page(t, c, view.Begin{})
	p.say("Ship the parser rewrite")
	p.until("the answer", 10*time.Second, p.has(view.Markdown, "Looking"))
}

func TestWhatAFrontendSaidLastIsHeardWhenItLeaves(t *testing.T) {
	e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"ok"}})
	for i := range 5 {
		c := e.client(t)
		p := e.page(t, c, view.Begin{})
		if i == 0 {
			p.until("the composer", 10*time.Second, func() bool { return len(p.Slots[view.Write]) == 1 })
		}
		p.say(fmt.Sprint("the last word ", i))
		p.screen.Close()
		start := time.Now()
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > 30*time.Second {
			t.Fatalf("leaving took %s", took)
		}
		testkit.WaitFor(t, 10*time.Second, func() bool { return len(e.runs()) == i+1 }, "the last message to start a run")
	}
}

type fakeDaemon struct {
	stops atomic.Int32
}

func (d *fakeDaemon) Status(context.Context) (app.DaemonStatus, error) {
	return app.DaemonStatus{Service: "not installed"}, nil
}

func (d *fakeDaemon) Restart() error { return nil }

func (d *fakeDaemon) Stop() error {
	d.stops.Add(1)
	return nil
}

func (d *fakeDaemon) Logs(int) (string, error) { return "", nil }

func hasDialog(p *page, label string) bool {
	for _, node := range p.Slots[view.Dialog] {
		if node.Kind == view.List && node.Label == label {
			return true
		}
	}
	return false
}

func TestDaemonStopFromALocalConnectionAsksForConfirmation(t *testing.T) {
	d := &fakeDaemon{}
	e := newEnvWith(t, testkit.Script{}, d)
	p := e.page(t, e.client(t), view.Begin{})
	p.screen.Do(view.Event{Do: view.Send, Value: "/daemon stop"})
	p.until("the stop confirmation", 10*time.Second, func() bool { return hasDialog(p, "Stop the daemon?") })
	if stops := d.stops.Load(); stops != 0 {
		t.Fatalf("opening the confirmation called Stop %d times, want 0", stops)
	}
}

func TestDaemonStopFromARemoteConnectionIsRefused(t *testing.T) {
	d := &fakeDaemon{}
	e := newEnvWith(t, testkit.Script{}, d)
	p := e.page(t, e.remoteClient(t, "remote"), view.Begin{})
	p.screen.Do(view.Event{Do: view.Send, Value: "/daemon stop"})
	p.until("the remote refusal", 10*time.Second, p.has(view.Notice, "daemon stop is only allowed from a local connection"))
	if hasDialog(p, "Stop the daemon?") {
		t.Fatal("a remote frontend opened the stop confirmation dialog")
	}
	if stops := d.stops.Load(); stops != 0 {
		t.Fatalf("a remote frontend called Stop %d times, want 0", stops)
	}
}

func TestTheDaemonKnowsWhereEachFrontendIs(t *testing.T) {
	for ssh, want := range map[string]preview.Kind{
		"":                                 preview.Local,
		"192.168.1.5 50000 192.168.1.9 22": preview.Direct,
		"203.0.113.5 50000 10.0.0.9 22":    preview.Tailnet,
	} {
		t.Setenv("SSH_CONNECTION", ssh)
		e := newEnv(t, testkit.Script{Delay: 5 * time.Millisecond})
		p := e.page(t, e.client(t), view.Begin{})
		p.say("Ship the parser rewrite")
		p.until("the run", 10*time.Second, func() bool { return len(e.runs()) == 1 && len(e.viewers.Of(e.runs()[0].ID())) == 1 })
		if got := e.viewers.Of(e.runs()[0].ID()); got[0].Kind != want {
			t.Errorf("SSH_CONNECTION %q: viewers = %+v, want kind %d", ssh, got, want)
		}
	}
}
