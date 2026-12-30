package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxBodyBytes   = 16 << 20
	errorBodyBytes = 4096
	closeTimeout   = 2 * time.Second
	sessionHeader  = "Mcp-Session-Id"
	versionHeader  = "Mcp-Protocol-Version"
)

var errResponseTooLarge = fmt.Errorf("mcp: response exceeds %d bytes", maxBodyBytes)

// HTTPError is a refusal by the web server in front of the tools.
type HTTPError struct {
	StatusCode int
	Status     string
	Body       string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return "mcp: HTTP " + e.Status
	}
	return "mcp: HTTP " + e.Status + ": " + e.Body
}

// NewHTTPConn talks to a server over streamable HTTP. A nil client is the
// default one.
func NewHTTPConn(ctx context.Context, endpoint string, headers map[string]string, client *http.Client) (*Conn, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("mcp: invalid endpoint: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("mcp: invalid endpoint %q: must be an http or https URL", endpoint)
	}
	if client == nil {
		client = http.DefaultClient
	}
	own := *client
	trip := &roundTripper{next: client.Transport, headers: make(http.Header, len(headers))}
	if trip.next == nil {
		trip.next = http.DefaultTransport
	}
	for key, value := range headers {
		trip.headers.Set(key, value)
	}
	own.Transport = trip
	transport := &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &own, DisableStandaloneSSE: true, MaxEventSize: maxBodyBytes}
	inner, err := transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	conn := newConn(inner, ServerInfo{})
	trip.version = func() string {
		if session := conn.session.Load(); session != nil {
			return session.InitializeResult().ProtocolVersion
		}
		return LatestProtocolVersion
	}
	return conn, nil
}

// roundTripper adds what the user configured to each request, and keeps what
// the server said when it refused one.
type roundTripper struct {
	next    http.RoundTripper
	headers http.Header
	version func() string
}

func (t *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	// The session is wrapped, so the SDK cannot tell its transport the version.
	req.Header.Set(versionHeader, t.version())
	for key, values := range t.headers {
		if _, taken := req.Header[key]; !taken {
			req.Header[key] = values
		}
	}
	if req.Method == http.MethodDelete {
		return t.leave(req)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// The SDK gives up a session that the server no longer knows.
	expired := resp.StatusCode == http.StatusNotFound && req.Header.Get(sessionHeader) != ""
	if resp.StatusCode >= http.StatusBadRequest && !expired {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, errorBodyBytes))
		refused := &HTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: strings.TrimSpace(string(body))}
		return nil, errors.Join(refused, readErr, resp.Body.Close())
	}
	if kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || kind != "text/event-stream" {
		resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxBodyBytes}
	}
	return resp, nil
}

// leave ends the session. A server that cannot be told forgets it by itself.
func (t *roundTripper) leave(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), closeTimeout)
	defer cancel()
	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err == nil {
		err = resp.Body.Close()
	}
	if err != nil {
		slog.Debug("mcp: end the session", "error", err)
	}
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req}, nil
}

type limitedBody struct {
	io.ReadCloser
	left int
}

func (b *limitedBody) Read(p []byte) (int, error) {
	// One byte more than allowed tells a full body from one that goes on.
	if len(p) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	if b.left -= n; b.left < 0 {
		return 0, errResponseTooLarge
	}
	return n, err
}
