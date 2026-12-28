package probe_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
)

func serveStatus(t *testing.T, status int, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		if body == "" {
			return
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("write body: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func closedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestHTTPAcceptsDefaultSuccessStatus(t *testing.T) {
	url := serveStatus(t, http.StatusOK, "")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 200") {
		t.Fatalf("HTTP = %q, %v, %v; want ok with HTTP 200", detail, ok, err)
	}
}

func TestHTTPAcceptsDefaultStatusAtUpperBoundary(t *testing.T) {
	url := serveStatus(t, 399, "")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 399") {
		t.Fatalf("HTTP = %q, %v, %v; want ok with HTTP 399", detail, ok, err)
	}
}

func TestHTTPRejectsDefaultStatusAtBoundary(t *testing.T) {
	url := serveStatus(t, http.StatusBadRequest, "")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url})
	if err != nil || ok || !strings.Contains(detail, "want 200 to 399") {
		t.Fatalf("HTTP = %q, %v, %v; want rejection of HTTP 400", detail, ok, err)
	}
}

func TestHTTPMatchesExpectedStatus(t *testing.T) {
	url := serveStatus(t, http.StatusCreated, "")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url, Status: http.StatusCreated})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 201") {
		t.Fatalf("HTTP = %q, %v, %v; want ok with HTTP 201", detail, ok, err)
	}
}

func TestHTTPRejectsUnexpectedStatus(t *testing.T) {
	url := serveStatus(t, http.StatusOK, "")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url, Status: http.StatusNoContent})
	if err != nil || ok || !strings.Contains(detail, "want 204") {
		t.Fatalf("HTTP = %q, %v, %v; want rejection wanting 204", detail, ok, err)
	}
}

func TestHTTPMatchesBodySubstring(t *testing.T) {
	url := serveStatus(t, http.StatusOK, "status=ready")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url, Contains: "ready"})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 200") {
		t.Fatalf("HTTP = %q, %v, %v; want ok with matching body", detail, ok, err)
	}
}

func TestHTTPMatchesBodySubstringInOpenStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, "ready"); err != nil {
			t.Errorf("write ready: %v", err)
			return
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: server.URL, Contains: "ready", Timeout: time.Second})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 200") {
		t.Fatalf("HTTP = %q, %v, %v; want ok as soon as the streamed body contains ready", detail, ok, err)
	}
}

func TestHTTPMatchesBodySubstringAcrossFlushedWrites(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher := w.(http.Flusher)
		if _, err := io.WriteString(w, "rea"); err != nil {
			t.Errorf("write first chunk: %v", err)
			return
		}
		flusher.Flush()
		if _, err := io.WriteString(w, "dy"); err != nil {
			t.Errorf("write second chunk: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: server.URL, Contains: "ready", Timeout: time.Second})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 200") {
		t.Fatalf("HTTP = %q, %v, %v; want ok when ready spans two flushed writes", detail, ok, err)
	}
}

func TestHTTPRejectsBodyWithoutSubstring(t *testing.T) {
	url := serveStatus(t, http.StatusOK, "status=booting")
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: url, Contains: "ready"})
	if err != nil || ok || !strings.Contains(detail, "does not contain") {
		t.Fatalf("HTTP = %q, %v, %v; want rejection without matching body", detail, ok, err)
	}
}

func TestHTTPReportsDialFailure(t *testing.T) {
	addr := closedAddress(t)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: "http://" + addr})
	if err != nil || ok || !strings.Contains(detail, addr) {
		t.Fatalf("HTTP = %q, %v, %v; want dial failure naming %s", detail, ok, err, addr)
	}
}

func TestHTTPRejectsMalformedURL(t *testing.T) {
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: "://bad"})
	if err == nil || ok {
		t.Fatalf("HTTP = %q, %v, %v; want a URL error", detail, ok, err)
	}
}

func TestHTTPDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: redirect.URL})
	if err != nil || !ok || !strings.Contains(detail, "HTTP 302") {
		t.Fatalf("HTTP = %q, %v, %v; want ok with HTTP 302 without following the redirect", detail, ok, err)
	}
}

func TestHTTPTimesOutBlockedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: server.URL, Timeout: 50 * time.Millisecond})
	if err != nil || ok || !strings.Contains(detail, "deadline exceeded") {
		t.Fatalf("HTTP = %q, %v, %v; want a timeout detail", detail, ok, err)
	}
}

func TestHTTPTimesOutBlockedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
			if _, err := io.WriteString(w, "ready"); err != nil {
				t.Errorf("write body: %v", err)
			}
		}
	}))
	t.Cleanup(server.Close)
	detail, ok, err := probe.HTTP(t.Context(), probe.HTTPCheck{URL: server.URL, Contains: "ready", Timeout: 50 * time.Millisecond})
	if err != nil || ok || !strings.Contains(detail, "deadline exceeded") {
		t.Fatalf("HTTP = %q, %v, %v; want a timeout detail while reading the body", detail, ok, err)
	}
}

func TestHTTPStopsWhenContextIsCanceledInFlight(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		detail string
		ok     bool
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		detail, ok, err := probe.HTTP(ctx, probe.HTTPCheck{URL: server.URL})
		done <- outcome{detail, ok, err}
	}()
	<-started
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) || got.ok || got.detail != "" {
		t.Fatalf("HTTP = %q, %v, %v; want context.Canceled with no detail", got.detail, got.ok, got.err)
	}
}

func TestHTTPStopsWhenContextIsCanceled(t *testing.T) {
	url := serveStatus(t, http.StatusOK, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	detail, ok, err := probe.HTTP(ctx, probe.HTTPCheck{URL: url})
	if !errors.Is(err, context.Canceled) || ok {
		t.Fatalf("HTTP = %q, %v, %v; want context.Canceled", detail, ok, err)
	}
}

func TestTCPReportsOpenPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	})
	addr := listener.Addr().String()
	detail, ok, err := probe.TCP(t.Context(), addr, time.Second)
	if err != nil || !ok || !strings.Contains(detail, addr) {
		t.Fatalf("TCP = %q, %v, %v; want open %s", detail, ok, err, addr)
	}
}

func TestTCPReportsClosedPort(t *testing.T) {
	addr := closedAddress(t)
	detail, ok, err := probe.TCP(t.Context(), addr, time.Second)
	if err != nil || ok || !strings.Contains(detail, addr) {
		t.Fatalf("TCP = %q, %v, %v; want closed %s", detail, ok, err, addr)
	}
}

func TestTCPStopsWhenContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	detail, ok, err := probe.TCP(ctx, closedAddress(t), time.Second)
	if !errors.Is(err, context.Canceled) || ok {
		t.Fatalf("TCP = %q, %v, %v; want context.Canceled", detail, ok, err)
	}
}

func TestValidateURLRejectsTargetsWithoutAnHTTPHost(t *testing.T) {
	for _, raw := range []string{"localhost:8080/health", "://bad", "ftp://example.test", "http://", "https:///path"} {
		if err := probe.ValidateURL(raw); err == nil {
			t.Errorf("ValidateURL(%q) = nil, want an error", raw)
		}
	}
}

func TestValidateURLRejectsAHostWithoutAName(t *testing.T) {
	if err := probe.ValidateURL("http://:80"); !errors.Is(err, probe.ErrURLHost) {
		t.Fatalf("ValidateURL = %v, want ErrURLHost", err)
	}
}

func TestValidateURLReportsAMalformedURL(t *testing.T) {
	err := probe.ValidateURL("http://localhost:notaport")
	if err == nil || errors.Is(err, probe.ErrURLHost) {
		t.Fatalf("ValidateURL = %v, want the URL parse error", err)
	}
}

func TestValidateURLAcceptsHTTPAndHTTPS(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:8080/health", "https://example.test/ready"} {
		if err := probe.ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want nil", raw, err)
		}
	}
}

func TestValidateTCPRejectsAddressesWithoutAHostPort(t *testing.T) {
	for _, addr := range []string{"localhost", "localhost:", ":80", "localhost:notaport", "localhost:0"} {
		if err := probe.ValidateTCP(addr); !errors.Is(err, probe.ErrTCPAddr) {
			t.Errorf("ValidateTCP(%q) = %v, want ErrTCPAddr", addr, err)
		}
	}
}

func TestValidateTCPAcceptsHostAndPort(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:80", "localhost:http"} {
		if err := probe.ValidateTCP(addr); err != nil {
			t.Errorf("ValidateTCP(%q) = %v, want nil", addr, err)
		}
	}
}

func TestPollReturnsWhenCheckPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		var ticks []int
		result, err := probe.Poll(t.Context(), probe.PollConfig{
			Interval: time.Second,
			Timeout:  10 * time.Second,
			OnTick: func(attempt int, _ string) {
				ticks = append(ticks, attempt)
			},
		}, func(context.Context) (string, bool, bool, error) {
			attempts++
			if attempts < 3 {
				return fmt.Sprintf("attempt %d", attempts), false, false, nil
			}
			return "ready", true, false, nil
		})
		if err != nil || !result.OK || result.Attempts != 3 || result.Detail != "ready" {
			t.Fatalf("Poll = %+v, %v; want ok at attempt 3 with detail ready", result, err)
		}
		if !slices.Equal(ticks, []int{1, 2, 3}) {
			t.Fatalf("ticks = %v, want [1 2 3]", ticks)
		}
	})
}

func TestPollStopsWhenCheckSaysStop(t *testing.T) {
	result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: time.Minute}, func(context.Context) (string, bool, bool, error) {
		return "binary not found", false, true, nil
	})
	if err != nil || !result.Stopped || result.OK || result.Attempts != 1 || result.Detail != "binary not found" {
		t.Fatalf("Poll = %+v, %v; want stopped on first attempt with its detail", result, err)
	}
}

func TestPollEndsAtTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: 2500 * time.Millisecond}, func(context.Context) (string, bool, bool, error) {
			return "still closed", false, false, nil
		})
		if !errors.Is(err, probe.ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
		if result.OK || result.Attempts != 3 || result.Detail != "still closed" {
			t.Fatalf("result = %+v, want 3 attempts, not ok and last detail", result)
		}
	})
}

func TestPollEndsBeforeTheDeadlineWhenTheNextCheckDoesNotFit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: 300 * time.Second, Timeout: 300 * time.Second}, func(context.Context) (string, bool, bool, error) {
			return "still closed", false, false, nil
		})
		if !errors.Is(err, probe.ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
		if result.OK || result.Attempts != 1 || result.Detail != "still closed" {
			t.Fatalf("result = %+v, want one attempt, not ok and its detail", result)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("Poll waited %s; want it to return once no check fits before the deadline", elapsed)
		}
	})
}

func TestPollEndsWhenContextIsCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stop := time.AfterFunc(500*time.Millisecond, cancel)
		defer stop.Stop()
		result, err := probe.Poll(ctx, probe.PollConfig{Interval: time.Second, Timeout: 10 * time.Second}, func(context.Context) (string, bool, bool, error) {
			return "not yet", false, false, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if result.OK || result.Attempts != 1 || result.Detail != "not yet" {
			t.Fatalf("result = %+v, want one attempt before cancellation", result)
		}
	})
}

func TestPollEndsAtTimeoutWhileCheckIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		var tickDetails []string
		result, err := probe.Poll(t.Context(), probe.PollConfig{
			Interval: time.Second,
			Timeout:  2 * time.Second,
			OnTick: func(_ int, detail string) {
				tickDetails = append(tickDetails, detail)
			},
		}, func(ctx context.Context) (string, bool, bool, error) {
			attempts++
			if attempts == 1 {
				return "HTTP 503", false, false, nil
			}
			<-ctx.Done()
			return "", false, false, ctx.Err()
		})
		if !errors.Is(err, probe.ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
		if result.OK || result.Attempts != 2 || result.Detail != "HTTP 503" {
			t.Fatalf("result = %+v, want 2 attempts, not ok and the last detail", result)
		}
		if !slices.Equal(tickDetails, []string{"HTTP 503", "HTTP 503"}) {
			t.Fatalf("ticks = %v, want the last detail kept for the blocked attempt", tickDetails)
		}
	})
}

func TestPollReturnsImmediatelyWhenContextIsAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := probe.Poll(ctx, probe.PollConfig{Interval: time.Second, Timeout: time.Minute}, func(context.Context) (string, bool, bool, error) {
		t.Error("check ran after the context was canceled")
		return "", false, false, nil
	})
	if !errors.Is(err, context.Canceled) || result.Attempts != 0 {
		t.Fatalf("result = %+v, err = %v; want no attempts and context.Canceled", result, err)
	}
}

func TestPollReturnsCheckError(t *testing.T) {
	checkErr := errors.New("bad url")
	result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: time.Minute}, func(context.Context) (string, bool, bool, error) {
		return "", false, false, checkErr
	})
	if !errors.Is(err, checkErr) || result.Attempts != 1 {
		t.Fatalf("result = %+v, err = %v; want check error after one attempt", result, err)
	}
}
