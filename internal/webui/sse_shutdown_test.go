package webui

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func addOpenRecord(t *testing.T, s *Server, id string) {
	t.Helper()
	ch := make(chan core.Event, 8)
	rec := newRecord(ch, nil, id, core.Task{Text: "stream forever"}, time.Now())
	s.store.add(rec)
	t.Cleanup(func() { close(ch) })
}

func TestStreamReturnsOnShutdown(t *testing.T) {
	s, _, _ := newTestServer(t)
	addOpenRecord(t, s, "run-shutdown")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		s.Shutdown()
		ts.Close()
	})

	resp, err := ts.Client().Get(ts.URL + "/runs/run-shutdown/stream")
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q", got)
	}

	done := make(chan struct{})
	body := make(chan string, 1)
	go func() {
		defer close(done)
		data, _ := io.ReadAll(resp.Body)
		body <- string(data)
	}()
	beforeShutdown := time.NewTimer(250 * time.Millisecond)
	defer beforeShutdown.Stop()
	select {
	case <-done:
		t.Fatal("stream ended before shutdown")
	case <-beforeShutdown.C:
	}

	start := time.Now()
	s.Shutdown()
	afterShutdown := time.NewTimer(2 * time.Second)
	defer afterShutdown.Stop()
	select {
	case <-done:
	case <-afterShutdown.C:
		t.Fatal("stream did not return after shutdown")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stream returned after %s", elapsed)
	}
	if data := <-body; strings.Contains(data, "event: end") {
		t.Fatalf("shutdown stream wrote an end event: %q", data)
	}
}

func TestHTTPServerShutdownWithOpenStream(t *testing.T) {
	s, _, _ := newTestServer(t)
	addOpenRecord(t, s, "run-http-shutdown")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	httpServer := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	httpServer.RegisterOnShutdown(s.Shutdown)
	t.Cleanup(func() {
		s.Shutdown()
		_ = httpServer.Close()
	})
	go func() {
		_ = httpServer.Serve(listener)
	}()

	resp, err := http.Get("http://" + listener.Addr().String() + "/runs/run-http-shutdown/stream")
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	beforeShutdown := time.NewTimer(250 * time.Millisecond)
	defer beforeShutdown.Stop()
	select {
	case <-done:
		t.Fatal("stream ended before shutdown")
	case <-beforeShutdown.C:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := httpServer.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown after %s: %v", time.Since(start), err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Shutdown took %s", elapsed)
	}
	afterShutdown := time.NewTimer(2 * time.Second)
	defer afterShutdown.Stop()
	select {
	case <-done:
	case <-afterShutdown.C:
		t.Fatal("client stream did not finish after shutdown")
	}
}
