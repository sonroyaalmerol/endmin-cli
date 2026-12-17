// Package tailnet puts the daemon on the user's tailnet, as a node of its own,
// so frontends reach it from any of the user's devices with nothing forwarded.
// Every connection says who it is from: only the logins allowed get in.
package tailnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

type Options struct {
	// Dir keeps the node's state, so it stays the same node.
	Dir      string
	Hostname string
	// AuthKey joins the node without a login in the browser; empty logs the
	// link to sign in with instead.
	AuthKey string
	// ControlURL is the server that runs the tailnet; empty is Tailscale's.
	ControlURL string
	// Allow are the logins let in; empty lets in the login that owns the node.
	Allow  []string
	Logger *slog.Logger
}

// Node is the daemon on the tailnet.
type Node struct {
	srv   *tsnet.Server
	lc    *local.Client
	allow []string
	log   *slog.Logger
	ctx   context.Context
	wg    sync.WaitGroup

	mu       sync.Mutex
	owner    string
	dnsName  string
	loginURL string
	up       bool
	ready    chan struct{}
}

// Start brings the node up. It returns at once; until the node is on the
// tailnet, LoginURL says where to sign it in.
func Start(ctx context.Context, opts Options) (*Node, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	n := &Node{allow: opts.Allow, log: opts.Logger, ctx: ctx, ready: make(chan struct{})}
	n.srv = &tsnet.Server{
		Dir:        opts.Dir,
		Hostname:   opts.Hostname,
		AuthKey:    opts.AuthKey,
		ControlURL: opts.ControlURL,
		Logf:       func(string, ...any) {},
		UserLogf:   n.userLog,
	}
	if err := n.srv.Start(); err != nil {
		return nil, err
	}
	lc, err := n.srv.LocalClient()
	if err != nil {
		return nil, errors.Join(err, n.srv.Close())
	}
	n.lc = lc
	n.wg.Go(func() { n.wait(ctx) })
	return n, nil
}

// userLog keeps the sign-in link tsnet tells the user about.
func (n *Node) userLog(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	// "To start this tsnet server, restart with TS_AUTHKEY set, or go to: URL"
	if _, link, ok := strings.Cut(line, "go to: "); ok {
		link = strings.TrimSpace(link)
		n.mu.Lock()
		n.loginURL = link
		n.mu.Unlock()
		n.log.Warn("tailnet: sign the daemon in to your tailnet", "url", link)
		return
	}
	n.log.Info("tailnet: " + line)
}

func (n *Node) wait(ctx context.Context) {
	status, err := n.srv.Up(ctx)
	if err != nil {
		if ctx.Err() == nil {
			n.log.Warn("tailnet: bring the node up", "error", err)
		}
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.up = true
	n.loginURL = ""
	if status.Self != nil {
		n.dnsName = strings.TrimSuffix(status.Self.DNSName, ".")
		// A tagged node belongs to nobody: its login is the one every tagged
		// machine shares, and must not let them all in.
		if profile, ok := status.User[status.Self.UserID]; ok && !status.Self.IsTagged() {
			n.owner = profile.LoginName
		}
	}
	if n.owner == "" && len(n.allow) == 0 {
		n.log.Warn("tailnet: this node is tagged, so it has no owner to let in; name the logins in tailscale.allow")
	}
	close(n.ready)
	n.log.Info("tailnet: the daemon is on the tailnet", "name", n.dnsName, "owner", n.owner)
}

// Ready is closed once the node is on the tailnet.
func (n *Node) Ready() <-chan struct{} { return n.ready }

// Status says whether the node is on the tailnet, its name there, and the
// link to sign it in while it is not.
func (n *Node) Status() (up bool, name, loginURL string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.up, n.dnsName, n.loginURL
}

// HasCertificate says whether the tailnet offers the node HTTPS.
func (n *Node) HasCertificate() bool { return len(n.srv.CertDomains()) > 0 }

// Listen accepts on the tailnet only the connections of allowed logins.
func (n *Node) Listen(addr string) (net.Listener, error) {
	ln, err := n.srv.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return &guarded{Listener: ln, node: n}, nil
}

// ListenTLS is Listen with the node's certificate, which the tailnet must
// offer HTTPS for.
func (n *Node) ListenTLS(addr string) (net.Listener, error) {
	ln, err := n.srv.ListenTLS("tcp", addr)
	if err != nil {
		return nil, err
	}
	return &guarded{Listener: ln, node: n}, nil
}

// ListenFunnel accepts from the whole internet, over TLS, on one of the ports
// Funnel offers: 443, 8443 or 10000. Nobody is checked: it is for what the
// user chose to make public.
func (n *Node) ListenFunnel(addr string) (net.Listener, error) {
	return n.srv.ListenFunnel("tcp", addr, tsnet.FunnelOnly())
}

// Allowed says whether the connection from remoteAddr may come in, and from
// which login it is.
func (n *Node) Allowed(ctx context.Context, remoteAddr string) (string, bool) {
	who, err := n.lc.WhoIs(ctx, remoteAddr)
	if err != nil || who.UserProfile == nil || who.Node == nil {
		return "", false
	}
	n.mu.Lock()
	owner := n.owner
	n.mu.Unlock()
	login := who.UserProfile.LoginName
	return login, admits(n.allow, owner, login, who.Node.IsTagged())
}

// admits decides who comes in: the logins allowed or, when none are named,
// the node's owner. A tagged machine is nobody's, so it never does.
func admits(allow []string, owner, login string, tagged bool) bool {
	if tagged || login == "" {
		return false
	}
	if len(allow) > 0 {
		return slices.ContainsFunc(allow, func(name string) bool { return strings.EqualFold(name, login) })
	}
	return strings.EqualFold(owner, login)
}

func (n *Node) Close() error {
	err := n.srv.Close()
	n.wg.Wait()
	return err
}

// guarded lets through only the connections of allowed logins.
type guarded struct {
	net.Listener
	node *Node
}

func (g *guarded) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		login, ok := g.node.Allowed(g.node.ctx, conn.RemoteAddr().String())
		if ok {
			return conn, nil
		}
		g.node.log.Warn("tailnet: refused a connection", "from", conn.RemoteAddr().String(), "login", login)
		if err := conn.Close(); err != nil {
			g.node.log.Debug("tailnet: close a refused connection", "error", err)
		}
	}
}
