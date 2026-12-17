package preview

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// target is what a preview shows: a server on this machine, or a folder.
type target struct {
	// name tells targets apart: http://localhost:3000, or a folder's path.
	name string
	url  *url.URL
	root *os.Root
	// page is the page to open first.
	page string
	// port is the port to serve at when it is free.
	port int
}

const folderPort = 8100

// resolve reads what a model asks to show: a port, a URL of this machine, or
// a file or folder in one of dirs.
func resolve(ctx context.Context, ask string, dirs []string) (*target, error) {
	ask = strings.TrimSpace(ask)
	if port, err := strconv.Atoi(strings.TrimPrefix(ask, ":")); err == nil {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("%d is no port", port)
		}
		ask = "http://localhost:" + strconv.Itoa(port)
	}
	if strings.HasPrefix(ask, "http://") || strings.HasPrefix(ask, "https://") {
		return server(ctx, ask)
	}
	return folder(ask, dirs)
}

func server(ctx context.Context, ask string) (*target, error) {
	at, err := url.Parse(ask)
	if err != nil {
		return nil, err
	}
	if !ofThisMachine(at.Hostname()) {
		return nil, fmt.Errorf("%s is not on this machine: only what runs here needs a preview", at.Host)
	}
	port, err := strconv.Atoi(at.Port())
	if err != nil {
		port = map[string]int{"http": 80, "https": 443}[at.Scheme]
	}
	base := &url.URL{Scheme: at.Scheme, Host: net.JoinHostPort("localhost", strconv.Itoa(port))}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", base.Host)
	if err != nil {
		return nil, fmt.Errorf("nothing answers on port %d; start the server first, in the background, and wait until it listens", port)
	}
	if err := conn.Close(); err != nil {
		return nil, err
	}
	page := at.EscapedPath()
	if at.RawQuery != "" {
		page += "?" + at.RawQuery
	}
	return &target{name: base.String(), url: base, page: page, port: port}, nil
}

func ofThisMachine(host string) bool {
	if host == "localhost" || host == "0.0.0.0" || host == "::" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func folder(ask string, dirs []string) (*target, error) {
	if len(dirs) == 0 {
		return nil, errors.New("there is no project folder to show files of")
	}
	if !filepath.IsAbs(ask) {
		ask = filepath.Join(dirs[0], ask)
	}
	full, err := filepath.EvalSymlinks(ask)
	if err != nil {
		return nil, err
	}
	within := false
	for _, dir := range dirs {
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, full)
		if err == nil && filepath.IsLocal(rel) && !hidden(filepath.ToSlash(rel)) {
			within = true
			break
		}
	}
	if !within {
		return nil, fmt.Errorf("%s is outside the project, or hidden", ask)
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	page := "/"
	if !info.IsDir() {
		page = "/" + url.PathEscape(filepath.Base(full))
		full = filepath.Dir(full)
	}
	root, err := os.OpenRoot(full)
	if err != nil {
		return nil, err
	}
	return &target{name: full, root: root, page: page, port: folderPort}, nil
}

func (t *target) close() error {
	if t.root != nil {
		return t.root.Close()
	}
	return nil
}

// handler serves the target to viewers of other machines, or a folder to any.
func (t *target) handler(log *slog.Logger) http.Handler {
	if t.root != nil {
		return pages(t.root)
	}
	return proxy(t.url, log)
}

// proxy passes requests on to a server that believes itself on localhost: it
// sees the address it listens at, as dev servers refuse others, and what it
// says of that address is put right for the viewer.
func proxy(to *url.URL, log *slog.Logger) http.Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	// A server of this machine has a certificate of its own making, if any.
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(log.Handler(), slog.LevelDebug),
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.SetXForwarded()
			r.Out.Host = to.Host
			for _, name := range []string{"Origin", "Referer"} {
				from, err := url.Parse(r.In.Header.Get(name))
				if err != nil || from.Host != r.In.Host {
					continue
				}
				from.Scheme, from.Host = to.Scheme, to.Host
				r.Out.Header.Set(name, from.String())
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if at, err := url.Parse(resp.Header.Get("Location")); err == nil && ofThisMachine(at.Hostname()) && at.Port() == to.Port() {
				at.Scheme, at.Host = "", ""
				if at.Path == "" {
					at.Path = "/"
				}
				resp.Header.Set("Location", at.String())
			}
			cookies := resp.Cookies()
			for _, cookie := range cookies {
				if !ofThisMachine(cookie.Domain) {
					return nil
				}
			}
			if len(cookies) > 0 {
				resp.Header.Del("Set-Cookie")
				for _, cookie := range cookies {
					cookie.Domain = ""
					resp.Header.Add("Set-Cookie", cookie.String())
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Debug("preview: the server does not answer", "target", to.Host, "error", err)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusBadGateway)
			if _, err := fmt.Fprintf(w, "<!doctype html><meta http-equiv=refresh content=2><title>Waiting</title><p>Nothing answers on port %s right now. This page tries again.", to.Port()); err != nil {
				return
			}
		},
	}
}

// pages serves a folder without its hidden files, fresh each time, and an
// app's index.html for the addresses the app itself routes.
func pages(root *os.Root) http.Handler {
	files := visible{root.FS()}
	serve := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" && path.Ext(name) == "" && !hidden(name) {
			if _, err := fs.Stat(files, name); errors.Is(err, fs.ErrNotExist) {
				if _, err := fs.Stat(files, "index.html"); err == nil {
					r = r.Clone(r.Context())
					r.URL.Path = "/"
				}
			}
		}
		serve.ServeHTTP(w, r)
	})
}

func hidden(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if len(part) > 1 && part[0] == '.' && part != ".." {
			return true
		}
	}
	return false
}

// visible is a folder without what starts with a dot: .env and .git are
// never for viewers.
type visible struct{ fs.FS }

func (v visible) Open(name string) (fs.File, error) {
	if hidden(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	file, err := v.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if dir, ok := file.(fs.ReadDirFile); ok {
		return visibleDir{dir}, nil
	}
	return file, nil
}

type visibleDir struct{ fs.ReadDirFile }

func (d visibleDir) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := d.ReadDirFile.ReadDir(n)
	shown := entries[:0]
	for _, entry := range entries {
		if !hidden(entry.Name()) {
			shown = append(shown, entry)
		}
	}
	return shown, err
}

// Seek lets the file server send parts of files.
func (d visibleDir) Seek(offset int64, whence int) (int64, error) {
	if seeker, ok := d.ReadDirFile.(interface {
		Seek(offset int64, whence int) (int64, error)
	}); ok {
		return seeker.Seek(offset, whence)
	}
	return 0, errors.ErrUnsupported
}
