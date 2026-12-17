// Package comeback receives a sign-in's browser on the machine the browser is
// on: it listens at the address the provider sends the browser back to, and
// hands on the address it came with.
package comeback

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Return is a browser expected back from a sign-in.
type Return struct {
	listener net.Listener
	path     string
	state    string
	who      string
}

// Listen expects the browser at redirect, an http address of this machine,
// with state, until Wait returns or ctx ends. who is the provider, for what
// the page says.
func Listen(ctx context.Context, redirect, state, who string) (*Return, error) {
	at, err := url.Parse(redirect)
	if err != nil {
		return nil, err
	}
	if at.Scheme != "http" || !loopback(at.Hostname()) || at.Port() == "" || state == "" {
		return nil, fmt.Errorf("comeback: %s does not come back to this machine", redirect)
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", at.Host)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() {
		if err := listener.Close(); err != nil {
			return // Wait closed it already.
		}
	})
	return &Return{listener: listener, path: at.Path, state: state, who: who}, nil
}

// ListenAnywhere expects the browser at a port of this machine and a path
// nobody can guess, for a provider that sends no state back. It returns the
// address to send the browser to.
func ListenAnywhere(ctx context.Context, who string) (*Return, string, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	context.AfterFunc(ctx, func() {
		if err := listener.Close(); err != nil {
			return // Wait closed it already.
		}
	})
	path := "/callback/" + rand.Text()
	return &Return{listener: listener, path: path, who: who}, "http://" + listener.Addr().String() + path, nil
}

// ListenFor is Listen for the sign-in page at link, which names where it
// sends the browser and with what state.
func ListenFor(ctx context.Context, link, who string) (*Return, error) {
	page, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	query := page.Query()
	return Listen(ctx, query.Get("redirect_uri"), query.Get("state"), who)
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Wait is the address the browser came back with. It waits until ctx ends,
// and listens no more after.
func (r *Return) Wait(ctx context.Context) (string, error) {
	back := make(chan string, 1)
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != r.path || r.state != "" && req.URL.Query().Get("state") != r.state {
				http.NotFound(w, req)
				return
			}
			text := fmt.Sprintf("Signed in to %s. You can close this page and go back to endmin.", r.who)
			if req.URL.Query().Get("code") == "" {
				text = r.who + " did not sign you in. Go back to endmin to see why."
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if _, err := fmt.Fprintln(w, text); err != nil {
				return
			}
			select {
			case back <- req.URL.String():
			default:
			}
		}),
	}
	var wait sync.WaitGroup
	defer wait.Wait()
	failed := make(chan error, 1)
	wait.Go(func() { failed <- server.Serve(r.listener) })
	select {
	case err := <-failed:
		return "", errors.Join(ctx.Err(), err)
	case came := <-back:
		// Let the page reach the browser.
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := server.Shutdown(closing); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return came, err
		}
		return came, nil
	case <-ctx.Done():
		return "", errors.Join(ctx.Err(), server.Close())
	}
}
