package main

import (
	"context"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
)

// startTailnet puts the daemon on the tailnet when the settings say so. A
// daemon that cannot join goes on without: this machine's frontends still
// reach it.
func startTailnet(ctx context.Context, store *settings.Store, agentDir string, logger *slog.Logger) (*tailnet.Node, error) {
	enabled, err := store.Bool("tailscale.enabled")
	if err != nil || !enabled {
		return nil, err
	}
	hostname, err := store.String("tailscale.hostname")
	if err != nil {
		return nil, err
	}
	allow, err := store.List("tailscale.allow")
	if err != nil {
		return nil, err
	}
	control, err := store.String("tailscale.control_url")
	if err != nil {
		return nil, err
	}
	key, ok, err := store.Secret(settings.SecretTailscale)
	if err != nil {
		return nil, err
	}
	if !ok {
		key = strings.TrimSpace(os.Getenv("TS_AUTHKEY"))
	}
	node, err := tailnet.Start(ctx, tailnet.Options{
		Dir:        filepath.Join(agentDir, "tailscale"),
		Hostname:   hostname,
		AuthKey:    key,
		Allow:      allow,
		ControlURL: control,
		Logger:     logger,
	})
	if err != nil {
		logger.Error("the daemon is not on the tailnet", "error", err)
		return nil, nil
	}
	return node, nil
}

// onTailnet serves frontends and the web UI on the tailnet until ctx ends,
// from when the node is up.
type onTailnet struct {
	node *tailnet.Node
	log  *slog.Logger
	// tls says the web UI has a certificate there.
	tls atomic.Bool
}

func (t *onTailnet) place() wire.Tailnet {
	up, name, login := t.node.Status()
	out := wire.Tailnet{Up: up, Name: name, LoginURL: login}
	if up && name != "" {
		out.URL = "http://" + name
		if t.tls.Load() {
			out.URL = "https://" + name
		}
	}
	return out
}

func (t *onTailnet) serve(ctx context.Context, server *daemon.Server, web *webServer) {
	select {
	case <-t.node.Ready():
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
	run("frontends", t.node.Listen, wire.Port, func(ln net.Listener) error { return server.ServeRemote(ctx, ln) })
	if web == nil {
		return
	}
	// Who comes in over the tailnet is known to be the user.
	handler := webui.Trusted(web.handler())
	answer := func(ln net.Listener) error { return web.serve(ctx, ln, handler) }
	run("the web UI", t.node.Listen, http80, answer)
	if t.node.HasCertificate() {
		t.tls.Store(run("the web UI", t.node.ListenTLS, https443, answer))
	}
}

const (
	http80   = 80
	https443 = 443
)

// webServer is the web UI, on any number of listeners.
type webServer struct {
	ui *webui.Server
	ln net.Listener
}

func (w *webServer) handler() http.Handler { return w.ui.Handler() }
