// Package preview shows the user what is being built, a dev server or a
// folder of pages on this machine, wherever they are: it works out how each
// frontend reaches this machine and serves the preview the same way, so
// nobody forwards a port.
package preview

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

// Kind is how a viewer reaches this machine.
type Kind int

const (
	// Local is a browser on this machine.
	Local Kind = iota
	// Direct is a browser on a machine that reaches an address of this one,
	// over a LAN or as ssh does.
	Direct
	// Tailnet is a browser on the user's tailnet.
	Tailnet
)

// Viewer is where somebody watches a run from.
type Viewer struct {
	Kind Kind
	// Client is the address a Direct viewer comes from, and Server the one of
	// this machine it reached.
	Client, Server netip.Addr
}

// FromSSH is the viewer whose terminal runs here over ssh, which sets
// SSH_CONNECTION to "client port server port". ok is false without ssh, or
// when the browser cannot reach the address ssh did: one behind a NAT that
// forwards only ssh.
func FromSSH(connection string) (viewer Viewer, ok bool) {
	fields := strings.Fields(connection)
	if len(fields) != 4 {
		return Viewer{}, false
	}
	return Between(fields[0], fields[2])
}

// Between is the viewer at client that reached this machine at server.
func Between(client, server string) (viewer Viewer, ok bool) {
	from, err := netip.ParseAddr(client)
	if err != nil {
		return Viewer{}, false
	}
	at, err := netip.ParseAddr(server)
	if err != nil {
		return Viewer{}, false
	}
	from, at = from.Unmap().WithZone(""), at.Unmap()
	if from.IsLoopback() {
		return Viewer{Kind: Local}, true
	}
	if at.IsUnspecified() || at.IsLoopback() || inside(at) && !inside(from) {
		return Viewer{}, false
	}
	return Viewer{Kind: Direct, Client: from, Server: at}, true
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10") // which tailnets use

// inside says the address is of a private network.
func inside(addr netip.Addr) bool {
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || carrierNAT.Contains(addr)
}

// Viewers knows who watches each run, and from where they did last.
type Viewers struct {
	mu     sync.Mutex
	runs   map[string]*watchers
	joined func(runID string, viewer Viewer)
}

type watchers struct {
	now  map[Viewer]int
	last Viewer
	seen bool
}

func NewViewers() *Viewers { return &Viewers{runs: map[string]*watchers{}} }

// Join counts a viewer of the run until the returned leave.
func (v *Viewers) Join(runID string, viewer Viewer) (leave func()) {
	if v == nil {
		return func() {}
	}
	v.mu.Lock()
	w := v.runs[runID]
	if w == nil {
		w = &watchers{now: map[Viewer]int{}}
		v.runs[runID] = w
	}
	w.now[viewer]++
	w.last, w.seen = viewer, true
	joined := v.joined
	v.mu.Unlock()
	if joined != nil {
		joined(runID, viewer)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if w.now[viewer]--; w.now[viewer] <= 0 {
				delete(w.now, viewer)
			}
		})
	}
}

// Of are the viewers of the run now, or else the last there was: one who
// left for a moment comes back from the same place more often than not.
func (v *Viewers) Of(runID string) []Viewer {
	v.mu.Lock()
	defer v.mu.Unlock()
	w := v.runs[runID]
	if w == nil || !w.seen {
		return nil
	}
	if len(w.now) == 0 {
		return []Viewer{w.last}
	}
	out := make([]Viewer, 0, len(w.now))
	for viewer := range w.now {
		out = append(out, viewer)
	}
	slices.SortFunc(out, func(a, b Viewer) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), a.Client.Compare(b.Client), a.Server.Compare(b.Server))
	})
	return out
}

func (v *Viewers) forget(runID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.runs, runID)
}
