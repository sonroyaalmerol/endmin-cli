package tailnet

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

func TestOnlyTheOwnerOrTheAllowedComeIn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		allow        []string
		owner, login string
		tagged, want bool
	}{
		{"the owner", nil, "me@example.com", "me@example.com", false, true},
		{"someone else on the tailnet", nil, "me@example.com", "you@example.com", false, false},
		{"anyone while the owner is unknown", nil, "", "me@example.com", false, false},
		{"nobody at all", nil, "", "", false, false},
		{"a tagged machine", nil, "me@example.com", "me@example.com", true, false},
		{"a tagged machine on a tagged node", nil, "", "tagged-devices", true, false},
		{"an allowed login", []string{"You@example.com"}, "me@example.com", "you@example.com", false, true},
		{"the owner when others are named", []string{"you@example.com"}, "me@example.com", "me@example.com", false, false},
		{"a tagged machine that is named", []string{"tagged-devices"}, "", "tagged-devices", true, false},
	} {
		if got := admits(tc.allow, tc.owner, tc.login, tc.tagged); got != tc.want {
			t.Errorf("%s: admitted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// fakeWatcher replays the notifications of one IPN bus session and then fails.
type fakeWatcher struct {
	notifies []ipn.Notify
	closed   bool
	i        int
}

func (w *fakeWatcher) Next() (ipn.Notify, error) {
	if w.i >= len(w.notifies) {
		return ipn.Notify{}, errors.New("the ipn bus ended")
	}
	n := w.notifies[w.i]
	w.i++
	return n, nil
}

func (w *fakeWatcher) Close() error {
	w.closed = true
	return nil
}

func TestWaitDoesNotMarkTheNodeUpBeforeItHasAddresses(t *testing.T) {
	n := &Node{log: slog.New(slog.DiscardHandler), ready: make(chan struct{})}
	var signingInUp bool
	var signingInURL string
	watcher := &fakeWatcher{notifies: []ipn.Notify{
		{ErrMessage: new("waiting for login")},
		{BrowseToURL: new("https://login.tailscale.com/a/123")},
		{State: new(ipn.Running)},
		{State: new(ipn.Running)},
	}}
	statuses := []*ipnstate.Status{
		{TailscaleIPs: nil},
		{
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
			Self:         &ipnstate.PeerStatus{DNSName: "endmin.tail-scale.ts.net.", UserID: tailcfg.UserID(1)},
			User:         map[tailcfg.UserID]tailcfg.UserProfile{1: {LoginName: "me@example.com"}},
		},
	}
	statusCalls := 0
	n.watch = func(context.Context, ipn.NotifyWatchOpt) (ipnWatcher, error) { return watcher, nil }
	n.status = func(context.Context) (*ipnstate.Status, error) {
		if statusCalls == 0 {
			signingInUp, _, signingInURL = n.Status()
		}
		s := statuses[min(statusCalls, len(statuses)-1)]
		statusCalls++
		return s, nil
	}
	runWait(t, n)
	if signingInUp || signingInURL != "https://login.tailscale.com/a/123" {
		t.Fatalf("while signing in status = (up=%v, loginURL=%q), want not up with the sign-in link", signingInUp, signingInURL)
	}
	up, name, loginURL := n.Status()
	if !up || name != "endmin.tail-scale.ts.net" || loginURL != "" {
		t.Fatalf("status = (up=%v, name=%q, loginURL=%q), want the node up with its name and no login URL", up, name, loginURL)
	}
	if n.owner != "me@example.com" {
		t.Fatalf("owner = %q, want %q", n.owner, "me@example.com")
	}
	if statusCalls != 2 {
		t.Fatalf("status calls = %d, want 2: one per notification while running, until the addresses arrive", statusCalls)
	}
}

func TestWaitRetriesAfterTransientIPNBusErrors(t *testing.T) {
	var pauses []time.Duration
	n := &Node{log: slog.New(slog.DiscardHandler), ready: make(chan struct{}), pause: func(_ context.Context, delay time.Duration) error {
		pauses = append(pauses, delay)
		return nil
	}}
	broken := &fakeWatcher{notifies: []ipn.Notify{{ErrMessage: new("waiting for login")}}}
	watches := 0
	want := &ipnstate.Status{
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		Self:         &ipnstate.PeerStatus{DNSName: "endmin.tail-scale.ts.net."},
	}
	n.watch = func(context.Context, ipn.NotifyWatchOpt) (ipnWatcher, error) {
		watches++
		switch watches {
		case 1:
			return nil, errors.New("the ipn bus is not ready")
		case 2:
			return broken, nil
		default:
			return &fakeWatcher{notifies: []ipn.Notify{{State: new(ipn.Running)}}}, nil
		}
	}
	n.status = func(context.Context) (*ipnstate.Status, error) { return want, nil }
	runWait(t, n)
	if !broken.closed {
		t.Fatal("the failed watcher was not closed before retrying")
	}
	if watches != 3 {
		t.Fatalf("watches = %d, want 3: a failed watch and a failed read both retry", watches)
	}
	if len(pauses) != 2 || pauses[0] != backoffBase || pauses[1] != backoffBase {
		t.Fatalf("pauses = %v, want [%v %v]: the backoff starts over once the bus delivers a notification", pauses, backoffBase, backoffBase)
	}
	select {
	case <-n.Ready():
	default:
		t.Fatal("Ready is not closed after the retry brought the node up")
	}
	if up, name, _ := n.Status(); !up || name != "endmin.tail-scale.ts.net" {
		t.Fatalf("status = (up=%v, name=%q), want the node up with its name", up, name)
	}
}

// runWait runs wait under a deadline so a stuck retry loop fails the test
// instead of hanging it.
func runWait(t *testing.T, n *Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.wait(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("wait did not return within 5s")
	}
}
