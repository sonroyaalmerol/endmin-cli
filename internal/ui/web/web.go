// Package web draws a screen of the daemon in a browser. Like the terminal
// it knows how each component of package view looks, as HTML, and nothing of
// what it is about: the daemon says what changed, the server here sends that
// part of the page as HTML, and a small script puts it in its place and
// sends back what the user did.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

//go:embed static
var static embed.FS

type Options struct {
	Screens *app.Screens
	// Open lets clients of other machines in, though nothing says who they
	// are. Nil lets none.
	Open   func() bool
	Logger *slog.Logger
}

// New serves the web UI.
func New(opts Options) (http.Handler, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	files, err := fs.Sub(static, "static")
	if err != nil {
		return nil, err
	}
	s := &server{opts: opts}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "index.html") })
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { s.say(w, "ok\n") })
	mux.HandleFunc("GET /screen/{id}", s.follow)
	mux.HandleFunc("POST /screen/{id}", s.event)
	return http.NewCrossOriginProtection().Handler(s.guard(mux)), nil
}

type server struct{ opts Options }

type trustedKey struct{}

// Trusted serves h to clients known to be the user, though on another
// machine, such as those a tailnet let in.
func Trusted(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), trustedKey{}, true)))
	})
}

func trusted(r *http.Request) bool {
	known, ok := r.Context().Value(trustedKey{}).(bool)
	return ok && known
}

// local says whether the request is from this machine and for it. A page of
// elsewhere can have its name point here, but not the name be localhost.
func local(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !loopback(host) {
		return false
	}
	name := r.Host
	if h, _, err := net.SplitHostPort(name); err == nil {
		name = h
	}
	return name == "localhost" || strings.HasSuffix(name, ".localhost") || loopback(strings.Trim(name, "[]"))
}

func loopback(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

// viewer is where the browser is.
func viewer(r *http.Request) preview.Viewer {
	if trusted(r) {
		return preview.Viewer{Kind: preview.Tailnet}
	}
	from, _, err := net.SplitHostPort(r.RemoteAddr)
	at, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if err != nil || !ok {
		return preview.Viewer{Kind: preview.Local}
	}
	to, _, err := net.SplitHostPort(at.String())
	if err != nil {
		return preview.Viewer{Kind: preview.Local}
	}
	if v, ok := preview.Between(from, to); ok {
		return v
	}
	return preview.Viewer{Kind: preview.Local}
}

// guard lets in who may use the daemon, which is to do anything on this
// machine, and sets what every answer carries.
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		if !trusted(r) && !local(r) && (s.opts.Open == nil || !s.opts.Open()) {
			http.Error(w, "endmin only answers this machine and your tailnet here. Turn on Tailscale in /setup to use it from your other devices, or, where everybody on this network may control this machine, set web.remote_config_writes.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) say(w io.Writer, text string) bool {
	if _, err := io.WriteString(w, text); err != nil {
		s.opts.Logger.Debug("web: write", "error", err)
		return false
	}
	return true
}

const (
	// paintEvery is how long a page is left alone between changes while text
	// streams, as each sends the whole of what grew.
	paintEvery = 80 * time.Millisecond
	// aliveEvery is how often a page without news hears that it is up.
	aliveEvery = 20 * time.Second
)

// follow opens a screen and sends its changes for as long as the browser
// listens. A browser that lost the link comes back by itself, naming the
// last change it has.
func (s *server) follow(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "this server cannot stream", http.StatusInternalServerError)
		return
	}
	query := r.URL.Query()
	screen, leave := s.opts.Screens.Open(view.Begin{
		ID: "web-" + r.PathValue("id"), Run: query.Get("run"), Cwd: query.Get("cwd"), Prompt: query.Get("prompt"),
	}, viewer(r))
	defer leave()
	seq := uint64(0)
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if n, err := strconv.ParseUint(last, 10, 64); err == nil {
			seq = n
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	alive := time.NewTicker(aliveEvery)
	defer alive.Stop()
	run := ""
	for {
		patches, last, wake := screen.Since(seq)
		now := screen.Run()
		if len(patches) > 0 || now != run {
			out := fragments(patches, screen.Node)
			if now != run {
				run = now
				out += tag("template", "data-op", "run", "data-id", run) + "</template>"
			}
			seq = last
			if !s.say(w, fmt.Sprintf("id: %d\ndata: %s\n\n", last, strings.ReplaceAll(out, "\n", "\ndata: "))) {
				return
			}
			flusher.Flush()
			select {
			case <-time.After(paintEvery):
			case <-r.Context().Done():
				return
			}
			continue
		}
		select {
		case <-wake:
		case <-alive.C:
			if !s.say(w, ": up\n\n") {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-screen.Done():
			return
		}
	}
}

// maxBody bounds what a browser sends at once, files included.
const maxBody = 32 << 20

func (s *server) event(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseMultipartForm(8 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	event := view.Event{Do: r.FormValue("do"), Value: r.FormValue("value"), Query: r.FormValue("query")}
	if r.MultipartForm != nil {
		for _, header := range r.MultipartForm.File["file"] {
			file, err := header.Open()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(file)
			if err := errors.Join(err, base.IgnoreClosed(file.Close())); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			event.Files = append(event.Files, view.File{Name: header.Filename, Type: header.Header.Get("Content-Type"), Data: data})
		}
	}
	for i, label := range r.Form["label"] {
		if i < len(event.Files) {
			event.Files[i].Label = label
		}
	}
	n, err := strconv.ParseUint(r.FormValue("n"), 10, 64)
	if err != nil {
		n = 0
	}
	screen, leave := s.opts.Screens.Open(view.Begin{ID: "web-" + r.PathValue("id")}, viewer(r))
	defer leave()
	screen.TakeEvent(n, event, local(r))
	w.WriteHeader(http.StatusNoContent)
}
