package preview

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Node is the daemon on the user's tailnet.
type Node interface {
	// Wanted says whether the user turned it on.
	Wanted() bool
	Status() (up bool, name, loginURL string)
	HasCertificate() bool
	Listen(addr string) (net.Listener, error)
	ListenTLS(addr string) (net.Listener, error)
	ListenFunnel(addr string) (net.Listener, error)
}

// Link is an address a preview opens at.
type Link struct {
	URL string
	// For says who it is for.
	For string
	// Yours says it is the one for where the user watches from.
	Yours bool
}

// Preview is something shown, and where.
type Preview struct {
	Target string
	Links  []Link
	// Hint is what would let more viewers in; empty when nothing is missing.
	Hint string
}

// Yours are the links for where the user is, or all when that is not known.
func (p Preview) Yours() []Link {
	var out []Link
	for _, link := range p.Links {
		if link.Yours {
			out = append(out, link)
		}
	}
	if out == nil {
		return p.Links
	}
	return out
}

type Options struct {
	// Node is nil for a daemon on no tailnet.
	Node    Node
	Viewers *Viewers
	// Announce tells a run's user of a link that suits where they came to
	// watch from since the preview opened.
	Announce func(runID, target string, link Link)
	Logger   *slog.Logger
}

// Service serves the previews of every run.
type Service struct {
	opts Options
	log  *slog.Logger
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu   sync.Mutex
	open map[string]*site
}

// site is a target being served.
type site struct {
	target  *target
	handler http.Handler
	runs    map[string]bool
	// doors are the listeners by what they are for.
	doors map[string]*door
	told  map[Viewer]bool
}

type door struct {
	listener net.Listener
	url      string
	server   *http.Server
	// port is the Funnel port of a public door.
	port int
	// guests may come in by a Direct door.
	guests *guests
}

// New makes the service, which ends with Close.
func New(ctx context.Context, opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Viewers == nil {
		opts.Viewers = NewViewers()
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &Service{opts: opts, log: opts.Logger, ctx: ctx, stop: stop, open: map[string]*site{}}
	opts.Viewers.mu.Lock()
	opts.Viewers.joined = s.joined
	opts.Viewers.mu.Unlock()
	return s
}

// ForRun are the previews of one run.
type ForRun interface {
	Open(ctx context.Context, ask string, public bool) (Preview, error)
	List() []Preview
	Stop(target string) int
}

// For is the service for a run that works in dirs.
func (s *Service) For(runID string, dirs []string) ForRun {
	return forRun{s: s, runID: runID, dirs: dirs}
}

type forRun struct {
	s     *Service
	runID string
	dirs  []string
}

func (r forRun) Open(ctx context.Context, ask string, public bool) (Preview, error) {
	return r.s.Open(ctx, r.runID, ask, r.dirs, public)
}

func (r forRun) List() []Preview { return r.s.List(r.runID) }

func (r forRun) Stop(target string) int { return r.s.Stop(r.runID, target) }

// Open shows ask, a port, URL, file or folder in dirs, to whoever watches the
// run, and to everyone with the link when public. Opening it again answers
// for where the viewers are by then.
func (s *Service) Open(ctx context.Context, runID, ask string, dirs []string, public bool) (Preview, error) {
	t, err := resolve(ctx, ask, dirs)
	if err != nil {
		return Preview{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return Preview{}, errors.Join(err, t.close())
	}
	at := s.open[t.name]
	if at == nil {
		at = &site{target: t, handler: t.handler(s.log), runs: map[string]bool{}, doors: map[string]*door{}, told: map[Viewer]bool{}}
		s.open[t.name] = at
	} else if err := t.close(); err != nil {
		s.log.Debug("preview: close a folder", "error", err)
	}
	at.runs[runID] = true
	if public {
		if err := s.openPublic(at); err != nil {
			if len(at.doors) == 0 && len(at.runs) == 1 {
				s.closeSite(at)
			}
			return Preview{}, err
		}
	}
	viewers := s.opts.Viewers.Of(runID)
	for _, viewer := range viewers {
		at.told[viewer] = true
	}
	return s.links(at, viewers, t.page), nil
}

// List are the run's previews.
func (s *Service) List(runID string) []Preview {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Preview
	for _, at := range s.open {
		if at.runs[runID] {
			out = append(out, s.links(at, s.opts.Viewers.Of(runID), at.target.page))
		}
	}
	slices.SortFunc(out, func(a, b Preview) int { return strings.Compare(a.Target, b.Target) })
	return out
}

// Stop ends the run's preview of target, as List names it, or all its
// previews when target is empty. It says how many ended.
func (s *Service) Stop(runID, target string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	ended := 0
	for name, at := range s.open {
		if !at.runs[runID] || target != "" && name != target {
			continue
		}
		ended++
		delete(at.runs, runID)
		if len(at.runs) == 0 {
			s.closeSite(at)
		}
	}
	return ended
}

// RunEnded ends what the run showed.
func (s *Service) RunEnded(runID string) {
	s.Stop(runID, "")
	s.opts.Viewers.forget(runID)
}

// Close ends every preview.
func (s *Service) Close() error {
	s.mu.Lock()
	s.stop()
	for _, at := range s.open {
		s.closeSite(at)
	}
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

func (s *Service) closeSite(at *site) {
	delete(s.open, at.target.name)
	for _, d := range at.doors {
		if d.server == nil {
			continue
		}
		// Serve may not have registered the listener yet.
		if err := d.server.Close(); err != nil {
			s.log.Debug("preview: stop serving", "url", d.url, "error", err)
		}
		if err := d.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.log.Debug("preview: close listener", "error", err)
		}
	}
	if err := at.target.close(); err != nil {
		s.log.Debug("preview: close a folder", "error", err)
	}
}

// joined tells the user of a link for the place they came to watch from,
// unless they heard of it.
func (s *Service) joined(runID string, viewer Viewer) {
	if s.opts.Announce == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.open {
		if !at.runs[runID] || at.told[viewer] {
			continue
		}
		at.told[viewer] = true
		for _, link := range s.links(at, []Viewer{viewer}, at.target.page).Links {
			if link.Yours {
				name := at.target.name
				s.wg.Go(func() { s.opts.Announce(runID, name, link) })
				break
			}
		}
	}
}

// links opens what viewers need and says where everything is.
func (s *Service) links(at *site, viewers []Viewer, page string) Preview {
	out := Preview{Target: at.target.name}
	wants := func(kind Kind) bool {
		return slices.ContainsFunc(viewers, func(v Viewer) bool { return v.Kind == kind })
	}
	add := func(d *door, who string, yours bool) {
		if d != nil {
			out.Links = append(out.Links, Link{URL: d.url + page, For: who, Yours: yours})
		}
	}
	add(s.local(at), "a browser on this machine", wants(Local))
	served := map[netip.Addr]bool{}
	unreached := false
	for _, viewer := range viewers {
		if viewer.Kind != Direct {
			continue
		}
		d := s.direct(at, viewer)
		unreached = unreached || d == nil
		if d != nil && !served[viewer.Server] {
			served[viewer.Server] = true
			add(d, "the machine the user connects from ("+viewer.Client.String()+"); it opens for no other", true)
		}
	}
	up, _, login := false, "", ""
	if s.opts.Node != nil {
		up, _, login = s.opts.Node.Status()
	}
	if up {
		add(s.tailnet(at), "any of the user's devices on their tailnet", wants(Tailnet) || unreached)
	}
	add(at.doors["public"], "anyone who has the link, anywhere", false)
	switch {
	case up:
	case login != "":
		out.Hint = "To open it from another device, the daemon has to be signed in to the tailnet at " + login + "."
	case s.opts.Node != nil && s.opts.Node.Wanted():
		out.Hint = "The daemon is still connecting to the tailnet; ask again in a moment for a link that works from other devices."
	default:
		out.Hint = "To open it from other devices, anywhere, the user can take the step \"Your other devices\" of /setup, which needs a click or two; offer it when they are not at this machine."
	}
	return out
}

// local is where a browser of this machine goes: to the server itself, or
// to a folder served here.
func (s *Service) local(at *site) *door {
	if d := at.doors["local"]; d != nil {
		return d
	}
	if at.target.url != nil {
		at.doors["local"] = &door{url: at.target.url.String()}
		return at.doors["local"]
	}
	ln, port := s.listen("127.0.0.1", at.target.port)
	if ln == nil {
		return nil
	}
	return s.serve(at, "local", ln, "http://localhost:"+strconv.Itoa(port), atHome(at.handler))
}

// atHome answers only to this machine's own name, so that no page of another
// site reaches a folder by having its name point here.
func atHome(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || !ofThisMachine(host) {
			http.Error(w, "This preview opens at localhost.", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// direct lets viewer in at the address of this machine it reached, and no one
// else there.
func (s *Service) direct(at *site, viewer Viewer) *door {
	name := "direct " + viewer.Server.String()
	if d := at.doors[name]; d != nil {
		d.guests.add(viewer.Client)
		return d
	}
	ln, port := s.listen(viewer.Server.String(), at.target.port)
	if ln == nil {
		return nil
	}
	invited := &guests{}
	invited.add(viewer.Client)
	d := s.serve(at, name, ln, "http://"+net.JoinHostPort(viewer.Server.String(), strconv.Itoa(port)), invited.only(at.handler))
	d.guests = invited
	return d
}

// listen listens at host on port or, when that is taken, such as by the
// server shown, on any.
func (s *Service) listen(host string, port int) (net.Listener, int) {
	var lc net.ListenConfig
	for _, try := range []int{port, 0} {
		ln, err := lc.Listen(s.ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(try)))
		if err != nil {
			s.log.Debug("preview: listen", "host", host, "port", try, "error", err)
			continue
		}
		at, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			return ln, try
		}
		return ln, at.Port
	}
	return nil, 0
}

// ownPorts are the daemon's own on the tailnet.
var ownPorts = []int{80, 443, 7879, 8443, 10000}

// tailnet serves at the same port on the tailnet, so that what a page says
// of its own address holds there too.
func (s *Service) tailnet(at *site) *door {
	if d := at.doors["tailnet"]; d != nil {
		return d
	}
	_, name, _ := s.opts.Node.Status()
	listen, scheme := s.opts.Node.Listen, "http"
	if s.opts.Node.HasCertificate() {
		listen, scheme = s.opts.Node.ListenTLS, "https"
	}
	port := at.target.port
	for range 20 {
		if !slices.Contains(ownPorts, port) {
			ln, err := listen(":" + strconv.Itoa(port))
			if err == nil {
				return s.serve(at, "tailnet", ln, scheme+"://"+net.JoinHostPort(name, strconv.Itoa(port)), at.handler)
			}
			s.log.Debug("preview: listen on the tailnet", "port", port, "error", err)
		}
		port = folderPort + (port+1)%1000
	}
	return nil
}

// funnelPorts are those Funnel offers, without the web UI's own.
var funnelPorts = []int{8443, 10000}

// openPublic serves to the internet, to those who have the link: the name of
// the machine is public knowledge, the key in the link is not.
func (s *Service) openPublic(at *site) error {
	if at.doors["public"] != nil {
		return nil
	}
	node := s.opts.Node
	if node == nil || !node.Wanted() {
		return errors.New("a public link needs Tailscale: the user has to take the step \"Your other devices\" of /setup first")
	}
	up, name, _ := node.Status()
	if !up {
		return errors.New("a public link needs Tailscale Funnel, and the daemon is not on the tailnet yet; see endmin-cli daemon status")
	}
	var errs error
	for _, port := range funnelPorts {
		if s.funnelled(port) {
			continue
		}
		ln, err := node.ListenFunnel(":" + strconv.Itoa(port))
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		key := rand.Text()
		d := s.serve(at, "public", ln, "https://"+net.JoinHostPort(name, strconv.Itoa(port)), locked(key, at.handler))
		d.url += "/" + keyPath + key
		d.port = port
		return nil
	}
	if errs == nil {
		return fmt.Errorf("%d previews are public already, as many as Funnel has ports for; stop one first", len(funnelPorts))
	}
	return fmt.Errorf("open a Tailscale Funnel: %w", errs)
}

func (s *Service) funnelled(port int) bool {
	for _, at := range s.open {
		if d := at.doors["public"]; d != nil && d.port == port {
			return true
		}
	}
	return false
}

func (s *Service) serve(at *site, name string, ln net.Listener, url string, handler http.Handler) *door {
	d := &door{listener: ln, url: url, server: &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelDebug)}}
	at.doors[name] = d
	s.wg.Go(func() {
		if err := d.server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			s.log.Warn("preview: serve", "url", url, "error", err)
		}
	})
	s.log.Info("preview: serving", "target", at.target.name, "at", url)
	return d
}

// guests are the addresses let in by a Direct door.
type guests struct {
	mu  sync.Mutex
	ips map[netip.Addr]bool
}

func (g *guests) add(ip netip.Addr) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ips == nil {
		g.ips = map[netip.Addr]bool{}
	}
	g.ips[ip] = true
}

func (g *guests) only(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, err := netip.ParseAddrPort(r.RemoteAddr)
		g.mu.Lock()
		invited := err == nil && g.ips[from.Addr().Unmap().WithZone("")]
		g.mu.Unlock()
		if !invited {
			http.Error(w, "This preview is for someone else.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const (
	keyPath   = ".endmin/"
	keyCookie = "__Host-endmin-preview"
)

// locked lets in who came once by the link with the key, which a cookie
// remembers, so that the key stays out of the app's own addresses.
func locked(key string, next http.Handler) http.Handler {
	same := func(given string) bool { return subtle.ConstantTimeCompare([]byte(given), []byte(key)) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex")
		w.Header().Set("Referrer-Policy", "same-origin")
		if rest, ok := strings.CutPrefix(r.URL.Path, "/"+keyPath); ok {
			given, page := rest, "/"
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				given, page = rest[:i], rest[i:]
			}
			if !same(given) {
				http.NotFound(w, r)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: keyCookie, Value: key, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			// The page is a path of this site, never another's address.
			to := *r.URL
			to.Scheme, to.Host, to.Path, to.RawPath = "", "", "/"+strings.TrimLeft(page, "/\\"), ""
			http.Redirect(w, r, to.String(), http.StatusSeeOther)
			return
		}
		cookie, err := r.Cookie(keyCookie)
		if err != nil || !same(cookie.Value) {
			http.NotFound(w, r)
			return
		}
		// The key is nothing the app needs to know.
		cookies := r.Cookies()
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if c.Name != keyCookie {
				r.AddCookie(c)
			}
		}
		next.ServeHTTP(w, r)
	})
}
