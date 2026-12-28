package tailnet

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// newTailnet is a tailnet inside the test, whose machines belong each to
// their own login, or all to one.
func newTailnet(t *testing.T, oneUser bool) string {
	t.Helper()
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	control := &testcontrol.Server{
		DERPMap:          integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		DNSConfig:        &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain:   "tail-scale.ts.net",
		Logf:             logger.Discard,
		AllNodesSameUser: oneUser,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	return control.HTTPTestServer.URL
}

// greeting is what another machine of the tailnet hears from the node.
func greeting(t *testing.T, oneUser bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	control := newTailnet(t, oneUser)
	node, err := Start(ctx, Options{Dir: t.TempDir(), Hostname: "endmin", ControlURL: control, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	select {
	case <-node.Ready():
	case <-ctx.Done():
		t.Fatal("the node did not join the tailnet")
	}
	if up, _, loginURL := node.Status(); !up || loginURL != "" {
		t.Fatalf("status = (up=%v, loginURL=%q), want the node up with no sign-in link left", up, loginURL)
	}
	ln, err := node.Listen(":7879")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "come in")
			_ = conn.Close()
		}
	}()
	other := &tsnet.Server{Dir: t.TempDir(), ControlURL: control, Hostname: "laptop", Store: new(mem.Store), Ephemeral: true, Logf: logger.Discard, UserLogf: logger.Discard}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.Up(ctx); err != nil {
		t.Fatal(err)
	}
	v4, _ := node.srv.TailscaleIPs()
	var conn net.Conn
	for conn == nil {
		dialCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		conn, err = other.Dial(dialCtx, "tcp", net.JoinHostPort(v4.String(), "7879"))
		stop()
		if err != nil && ctx.Err() != nil {
			t.Fatalf("dial the node: %v", err)
		}
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	heard, _ := io.ReadAll(conn)
	return string(heard)
}

func TestTheOwnersOtherMachinesComeIn(t *testing.T) {
	if got := greeting(t, true); got != "come in" {
		t.Fatalf("another machine of the owner heard %q, want to be let in", got)
	}
}

func TestOtherLoginsOfTheTailnetStayOut(t *testing.T) {
	if got := greeting(t, false); got != "" {
		t.Fatalf("a machine of another login heard %q, want nothing", got)
	}
}

func TestMarkUpClosesReadyOnce(t *testing.T) {
	node := &Node{log: slog.New(slog.DiscardHandler), ready: make(chan struct{})}
	status := &ipnstate.Status{}
	node.markUp(status)
	node.markUp(status)
	select {
	case <-node.Ready():
	default:
		t.Fatal("Ready is still open after markUp")
	}
}

func TestZeroNodeCloseIsHarmless(t *testing.T) {
	var node Node
	if err := node.Close(); err != nil {
		t.Fatalf("Close on a zero Node = %v, want nil", err)
	}
}

func TestCloseReturnsWhileUnauthenticated(t *testing.T) {
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	stop := make(chan struct{})
	control := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-stop
	}))
	t.Cleanup(control.Close)
	t.Cleanup(func() { close(stop) })
	node, err := Start(t.Context(), Options{Dir: t.TempDir(), Hostname: "endmin", ControlURL: control.URL, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- node.Close() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return within 5s while the node was still unauthenticated and the parent context was live")
	}
}
