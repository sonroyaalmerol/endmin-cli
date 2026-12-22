package probe

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveBody(t *testing.T, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestHTTPMatchesContainsWithinBodyLimit(t *testing.T) {
	filler := strings.Repeat("a", maxBody-len("ready"))
	url := serveBody(t, filler+"ready")
	detail, ok, err := HTTP(t.Context(), HTTPCheck{URL: url, Contains: "ready"})
	if err != nil || !ok || strings.Contains(detail, "truncated") {
		t.Fatalf("HTTP = %q, %v, %v; want ok without truncation at %d bytes", detail, ok, err, maxBody)
	}
}

func TestHTTPRejectsContainsAfterBodyLimit(t *testing.T) {
	url := serveBody(t, strings.Repeat("a", maxBody)+"ready")
	detail, ok, err := HTTP(t.Context(), HTTPCheck{URL: url, Contains: "ready"})
	if err != nil || ok || !strings.Contains(detail, fmt.Sprintf("in the first %d bytes", maxBody)) {
		t.Fatalf("HTTP = %q, %v, %v; want rejection mentioning the %d byte limit", detail, ok, err, maxBody)
	}
}

func TestHTTPMatchesContainsAtStartOfLargeBody(t *testing.T) {
	url := serveBody(t, "ready"+strings.Repeat("a", maxBody))
	detail, ok, err := HTTP(t.Context(), HTTPCheck{URL: url, Contains: "ready"})
	if err != nil || !ok || strings.Contains(detail, "truncated") {
		t.Fatalf("HTTP = %q, %v, %v; want ok without truncation when the match precedes the %d byte limit", detail, ok, err, maxBody)
	}
}
