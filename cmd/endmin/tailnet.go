package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/tailnet"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/web"
)

// tailnetPlace is the daemon's place on the tailnet, which the user can turn
// on while it runs. Until then it is nowhere.
type tailnetPlace struct {
	ctx      context.Context
	store    *settings.Store
	agentDir string
	log      *slog.Logger
	wg       sync.WaitGroup
	// tls says the web UI has a certificate there.
	tls atomic.Bool

	mu   sync.Mutex
	node *tailnet.Node
	// nodeCtx ends, through stop, what is served on node when the daemon
	// leaves the tailnet.
	nodeCtx context.Context
	stop    context.CancelFunc
	// joined is what node was started with.
	joined tailnetSettings
	// server and web are what is served there, once they are.
	server *daemon.Server
	web    *webServer
}

var errNoTailnet = errors.New("the daemon is on no tailnet")

func (t *tailnetPlace) get() *tailnet.Node {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.node
}

// begin joins the tailnet when the settings say so. A daemon that cannot
// goes on without: this machine's frontends still reach it.
func (t *tailnetPlace) begin() error {
	enabled, err := t.store.Bool("tailscale.enabled")
	if err != nil || !enabled {
		return err
	}
	if err := t.join(); err != nil {
		t.log.Error("the daemon is not on the tailnet", "error", err)
	}
	return nil
}

// Enable joins the tailnet now and whenever the daemon starts.
func (t *tailnetPlace) Enable() error {
	if err := t.store.Set("tailscale.enabled", "true"); err != nil {
		return err
	}
	return t.join()
}

// tailnetSettings are the settings a tailnet node is started with.
type tailnetSettings struct {
	hostname, control string
	allow             []string
}

func (t *tailnetPlace) settings() (tailnetSettings, error) {
	hostname, err := t.store.String("tailscale.hostname")
	if err != nil {
		return tailnetSettings{}, err
	}
	allow, err := t.store.List("tailscale.allow")
	if err != nil {
		return tailnetSettings{}, err
	}
	control, err := t.store.String("tailscale.control_url")
	if err != nil {
		return tailnetSettings{}, err
	}
	return tailnetSettings{hostname: hostname, control: control, allow: allow}, nil
}

func (t *tailnetPlace) join() error {
	want, err := t.settings()
	if err != nil {
		return err
	}
	hostname, allow, control := want.hostname, want.allow, want.control
	key, ok, err := t.store.Secret(settings.SecretTailscale)
	if err != nil {
		return err
	}
	if !ok {
		key = strings.TrimSpace(os.Getenv("TS_AUTHKEY"))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.node != nil {
		return nil
	}
	if err := t.ctx.Err(); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(t.ctx)
	node, err := tailnet.Start(ctx, tailnet.Options{
		Dir:        filepath.Join(t.agentDir, "tailscale"),
		Hostname:   hostname,
		AuthKey:    key,
		Allow:      allow,
		ControlURL: control,
		Logger:     t.log,
	})
	if err != nil {
		stop()
		return err
	}
	t.node, t.nodeCtx, t.stop, t.joined = node, ctx, stop, want
	if t.server != nil {
		t.wg.Go(func() { t.answer(ctx, node) })
	}
	return nil
}

// Reconcile puts the daemon on the tailnet, or takes it off, as the settings
// say now. A daemon on it joins again, so a changed name, control server or
// allow list applies.
func (t *tailnetPlace) Reconcile() {
	enabled, err := t.store.Bool("tailscale.enabled")
	if err != nil {
		t.log.Warn("tailnet: read the settings", "error", err)
		return
	}
	want, err := t.settings()
	if err != nil {
		t.log.Warn("tailnet: read the settings", "error", err)
		return
	}
	t.mu.Lock()
	on, same := t.node != nil, t.joined.hostname == want.hostname && t.joined.control == want.control && slices.Equal(t.joined.allow, want.allow)
	t.mu.Unlock()
	if on == enabled && (!on || same) {
		return
	}
	t.leave()
	if !enabled {
		return
	}
	if err := t.join(); err != nil {
		t.log.Error("the daemon is not on the tailnet", "error", err)
	}
}

func (t *tailnetPlace) leave() {
	t.mu.Lock()
	node, stop := t.node, t.stop
	t.node, t.nodeCtx, t.stop = nil, nil, nil
	t.mu.Unlock()
	if stop != nil {
		stop()
	}
	if node != nil {
		if err := node.Close(); err != nil {
			t.log.Warn("tailnet: leave", "error", err)
		}
	}
}

// serve says what to serve on the tailnet, now or once the daemon joins it.
func (t *tailnetPlace) serve(server *daemon.Server, web *webServer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.server, t.web = server, web
	if node, ctx := t.node, t.nodeCtx; node != nil {
		t.wg.Go(func() { t.answer(ctx, node) })
	}
}

// Close leaves the tailnet, after its context ended.
func (t *tailnetPlace) Close() error {
	t.wg.Wait()
	if node := t.get(); node != nil {
		return node.Close()
	}
	return nil
}

// Wanted says whether the daemon is to be on the tailnet, and Status where
// it is.
func (t *tailnetPlace) Wanted() bool { return t.get() != nil }

func (t *tailnetPlace) Status() (up bool, name, loginURL string) {
	if node := t.get(); node != nil {
		return node.Status()
	}
	return false, "", ""
}

func (t *tailnetPlace) HasCertificate() bool {
	node := t.get()
	return node != nil && node.HasCertificate()
}

func (t *tailnetPlace) Listen(addr string) (net.Listener, error) {
	if node := t.get(); node != nil {
		return node.Listen(addr)
	}
	return nil, errNoTailnet
}

func (t *tailnetPlace) ListenTLS(addr string) (net.Listener, error) {
	if node := t.get(); node != nil {
		return node.ListenTLS(addr)
	}
	return nil, errNoTailnet
}

func (t *tailnetPlace) ListenFunnel(addr string) (net.Listener, error) {
	if node := t.get(); node != nil {
		return node.ListenFunnel(addr)
	}
	return nil, errNoTailnet
}

func (t *tailnetPlace) place() *wire.Tailnet {
	if !t.Wanted() {
		return nil
	}
	up, name, login := t.Status()
	out := &wire.Tailnet{Up: up, Name: name, LoginURL: login}
	if up && name != "" {
		out.URL = "http://" + name
		if t.tls.Load() {
			out.URL = "https://" + name
		}
	}
	return out
}

// answer serves frontends and the web UI on the tailnet, from when the node
// is up until the daemon ends.
func (t *tailnetPlace) answer(ctx context.Context, node *tailnet.Node) {
	select {
	case <-node.Ready():
	case <-ctx.Done():
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	run := func(what string, listen func(string) (net.Listener, error), port int, answer func(net.Listener) error) bool {
		ln, err := listen(":" + strconv.Itoa(port))
		if err != nil {
			t.log.Warn("tailnet: listen", "for", what, "port", port, "error", err)
			return false
		}
		wg.Go(func() {
			if err := answer(ln); err != nil {
				t.log.Warn("tailnet: serve", "for", what, "port", port, "error", err)
			}
		})
		return true
	}
	run("frontends", node.Listen, wire.Port, func(ln net.Listener) error { return t.server.ServeRemote(ctx, ln) })
	if t.web == nil {
		return
	}
	// Who comes in over the tailnet is known to be the user.
	handler := web.Trusted(t.web.handler)
	answer := func(ln net.Listener) error { return t.web.serve(ctx, ln, handler) }
	run("the web UI", node.Listen, http80, answer)
	if node.HasCertificate() {
		t.tls.Store(run("the web UI", node.ListenTLS, https443, answer))
	}
}

const (
	http80   = 80
	https443 = 443
)

// webServer is the web UI, on any number of listeners.
type webServer struct {
	handler http.Handler
	log     *slog.Logger

	mu   sync.Mutex
	ln   net.Listener
	ctx  context.Context
	stop context.CancelFunc
	errs chan error
	wg   sync.WaitGroup
}

// url is where a browser on this machine finds it; empty without one.
func (w *webServer) url() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	addr := w.ln.Addr().String()
	w.mu.Unlock()
	if host, port, err := net.SplitHostPort(addr); err == nil && (host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	return "http://" + addr
}
