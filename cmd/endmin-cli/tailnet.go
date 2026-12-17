package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/daemon"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/tailnet"
	"github.com/sonroyaalmerol/endmin-cli/internal/web"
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

func (t *tailnetPlace) join() error {
	hostname, err := t.store.String("tailscale.hostname")
	if err != nil {
		return err
	}
	allow, err := t.store.List("tailscale.allow")
	if err != nil {
		return err
	}
	control, err := t.store.String("tailscale.control_url")
	if err != nil {
		return err
	}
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
	node, err := tailnet.Start(t.ctx, tailnet.Options{
		Dir:        filepath.Join(t.agentDir, "tailscale"),
		Hostname:   hostname,
		AuthKey:    key,
		Allow:      allow,
		ControlURL: control,
		Logger:     t.log,
	})
	if err != nil {
		return err
	}
	t.node = node
	if t.server != nil {
		t.wg.Go(func() { t.answer(node) })
	}
	return nil
}

// serve says what to serve on the tailnet, now or once the daemon joins it.
func (t *tailnetPlace) serve(server *daemon.Server, web *webServer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.server, t.web = server, web
	if node := t.node; node != nil {
		t.wg.Go(func() { t.answer(node) })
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
func (t *tailnetPlace) answer(node *tailnet.Node) {
	select {
	case <-node.Ready():
	case <-t.ctx.Done():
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
	run("frontends", node.Listen, wire.Port, func(ln net.Listener) error { return t.server.ServeRemote(t.ctx, ln) })
	if t.web == nil {
		return
	}
	// Who comes in over the tailnet is known to be the user.
	handler := web.Trusted(t.web.handler)
	answer := func(ln net.Listener) error { return t.web.serve(t.ctx, ln, handler) }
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
	ln      net.Listener
}

// url is where a browser on this machine finds it; empty without one.
func (w *webServer) url() string {
	if w == nil {
		return ""
	}
	addr := w.ln.Addr().String()
	if host, port, err := net.SplitHostPort(addr); err == nil && (host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	return "http://" + addr
}
