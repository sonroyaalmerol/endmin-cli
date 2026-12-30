package mcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

// webServer opens sessions named "s1" and leaves everything else to answer.
type webServer struct {
	version string
	answer  func(w http.ResponseWriter, asked reply)

	mu   sync.Mutex
	seen []string
}

func (s *webServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var asked reply
	_ = json.NewDecoder(r.Body).Decode(&asked)
	s.mu.Lock()
	s.seen = append(s.seen, strings.Join([]string{r.Method, asked.Method, r.Header.Get("Mcp-Session-Id"), r.Header.Get("Mcp-Protocol-Version"), r.Header.Get("Authorization")}, " "))
	s.mu.Unlock()
	switch {
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case asked.Method == "initialize":
		w.Header().Set("Mcp-Session-Id", "s1")
		writeResult(w, asked, `{"protocolVersion":"`+s.version+`","capabilities":{},"serverInfo":{"name":"web","version":"1"}}`)
	case asked.ID == nil:
		w.WriteHeader(http.StatusAccepted)
	default:
		s.answer(w, asked)
	}
}

func writeResult(w http.ResponseWriter, asked reply, result string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, asked.ID, result)
}

func dialWeb(t *testing.T, web *webServer) *mcp.Conn {
	t.Helper()
	if web.version == "" {
		web.version = mcp.LatestProtocolVersion
	}
	server := httptest.NewServer(web)
	t.Cleanup(server.Close)
	conn, err := mcp.NewHTTPConn(t.Context(), server.URL, map[string]string{"Authorization": "Bearer secret"}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return conn
}

func TestHTTPRequestsCarryTheSessionVersionAndHeaders(t *testing.T) {
	web := &webServer{version: "2025-06-18", answer: func(w http.ResponseWriter, asked reply) {
		writeResult(w, asked, `{"content":[{"type":"text","text":"one"},{"type":"text","text":"two"}],"isError":true}`)
	}}
	conn := dialWeb(t, web)
	result, err := conn.CallTool(t.Context(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil || result.Text != "one\ntwo" || !result.IsError {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	web.mu.Lock()
	defer web.mu.Unlock()
	want := []string{
		"POST initialize  2025-11-25 Bearer secret",
		"POST notifications/initialized s1 2025-11-25 Bearer secret",
		"POST tools/call s1 2025-06-18 Bearer secret",
		"DELETE  s1 2025-06-18 Bearer secret",
	}
	if !slices.Equal(web.seen, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(web.seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestHTTPAnswersComeAsAStreamToo(t *testing.T) {
	conn := dialWeb(t, &webServer{answer: func(w http.ResponseWriter, asked reply) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": keep-alive\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":9999,\"result\":{}}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"streamed\"}]}}\n\n", asked.ID)
	}})
	if result, err := conn.CallTool(t.Context(), "x", nil); err != nil || result.Text != "streamed" {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestAnHTTPFailureCostsOneCallOnly(t *testing.T) {
	failures := map[string]func(w http.ResponseWriter, asked reply){
		"status": func(w http.ResponseWriter, _ reply) { http.Error(w, "upstream down", http.StatusInternalServerError) },
		"denied": func(w http.ResponseWriter, _ reply) { http.Error(w, "upstream down", http.StatusForbidden) },
		"answer": func(w http.ResponseWriter, asked reply) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"bad arguments"}}`, asked.ID)
		},
		"silence": func(w http.ResponseWriter, _ reply) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
		},
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			failed := false
			conn := dialWeb(t, &webServer{answer: func(w http.ResponseWriter, asked reply) {
				if !failed {
					failed = true
					fail(w, asked)
					return
				}
				writeResult(w, asked, `{"content":[]}`)
			}})
			_, err := conn.CallTool(t.Context(), "x", nil)
			status, isStatus := errors.AsType[*mcp.HTTPError](err)
			answer, isAnswer := errors.AsType[*mcp.Error](err)
			switch name {
			case "status", "denied":
				if !isStatus || status.Body != "upstream down" {
					t.Fatalf("err = %v, want what the server said", err)
				}
			case "answer":
				if !isAnswer || answer.Code != mcp.CodeInvalidParams || answer.Message != "bad arguments" {
					t.Fatalf("err = %v, want the server's error", err)
				}
			default:
				if err == nil {
					t.Fatal("a call without an answer must fail")
				}
			}
			if _, err := conn.CallTool(t.Context(), "x", nil); err != nil || !conn.Alive() {
				t.Fatalf("next call: %v", err)
			}
		})
	}
}

func TestAnHTTPConnectionEndsWith(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter, asked reply){
		"its session": func(w http.ResponseWriter, _ reply) { http.NotFound(w, nil) },
		"an endless answer": func(w http.ResponseWriter, asked reply) {
			writeResult(w, asked, `{"content":[]}`+strings.Repeat(" ", 16<<20))
		},
	} {
		t.Run(name, func(t *testing.T) {
			conn := dialWeb(t, &webServer{answer: answer})
			if _, err := conn.CallTool(t.Context(), "x", nil); err == nil || conn.Alive() {
				t.Fatalf("err = %v, alive = %v; want a connection to replace", err, conn.Alive())
			}
		})
	}
}

func TestNewHTTPConnValidatesEndpoint(t *testing.T) {
	for _, endpoint := range []string{"ftp://example.com/mcp", "http://", "://bad", "file:///tmp/mcp"} {
		if _, err := mcp.NewHTTPConn(t.Context(), endpoint, nil, nil); err == nil {
			t.Errorf("NewHTTPConn(%q) must fail", endpoint)
		}
	}
	if _, err := mcp.NewHTTPConn(t.Context(), "https://example.com/mcp", nil, nil); err != nil {
		t.Error(err)
	}
}
