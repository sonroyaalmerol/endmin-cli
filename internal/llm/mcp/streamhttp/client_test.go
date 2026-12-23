package streamhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/streamhttp"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func writeJSONResult(w http.ResponseWriter, id json.RawMessage, result string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(id)+`,"result":`+result+`}`)
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	body, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   *mcp.Error      `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &mcp.Error{Code: code, Message: message},
	})
	if err != nil {
		panic(err)
	}
	_, _ = w.Write(body)
}

func initializeReply(w http.ResponseWriter, id json.RawMessage) {
	writeJSONResult(w, id, `{"protocolVersion":"`+mcp.LatestProtocolVersion+`","capabilities":{},"serverInfo":{"name":"mock","version":"1"}}`)
}

func TestInitializeSendsInitializedNotificationAndCloseDeletesSession(t *testing.T) {
	var mu sync.Mutex
	var methods []string
	deleteSession := ""
	deleteProtocol := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			methods = append(methods, http.MethodDelete)
			deleteSession = r.Header.Get("Mcp-Session-Id")
			deleteProtocol = r.Header.Get("MCP-Protocol-Version")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST or DELETE", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", r.Header.Get("Content-Type"))
		}
		if !strings.Contains(r.Header.Get("Accept"), "application/json") || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			t.Errorf("Accept = %q, want application/json and text/event-stream", r.Header.Get("Accept"))
		}
		if r.Header.Get("MCP-Protocol-Version") != mcp.LatestProtocolVersion {
			t.Errorf("MCP-Protocol-Version = %q, want %q", r.Header.Get("MCP-Protocol-Version"), mcp.LatestProtocolVersion)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		methods = append(methods, env.Method)
		mu.Unlock()
		switch env.Method {
		case mcp.MethodInitialize:
			var params struct {
				ProtocolVersion string         `json:"protocolVersion"`
				ClientInfo      mcp.ServerInfo `json:"clientInfo"`
			}
			if err := json.Unmarshal(env.Params, &params); err != nil {
				t.Errorf("decode initialize params: %v", err)
			}
			if params.ProtocolVersion != mcp.LatestProtocolVersion {
				t.Errorf("protocolVersion = %q, want %q", params.ProtocolVersion, mcp.LatestProtocolVersion)
			}
			if params.ClientInfo.Name != "endmin-cli" || params.ClientInfo.Version == "" {
				t.Errorf("clientInfo = %+v, want name endmin-cli and non-empty version", params.ClientInfo)
			}
			if len(env.ID) == 0 {
				t.Errorf("initialize request has no id")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Mcp-Session-Id", "session-1")
			initializeReply(w, env.ID)
		case mcp.NotificationInitialized:
			if len(env.ID) != 0 {
				t.Errorf("initialized notification carried id %s", env.ID)
			}
			if r.Header.Get("Mcp-Session-Id") != "session-1" {
				t.Errorf("initialized notification session = %q, want session-1", r.Header.Get("Mcp-Session-Id"))
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unexpected method %q", env.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize() = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 3 || methods[0] != mcp.MethodInitialize || methods[1] != mcp.NotificationInitialized || methods[2] != http.MethodDelete {
		t.Fatalf("methods = %v, want initialize, notifications/initialized, DELETE", methods)
	}
	if deleteSession != "session-1" {
		t.Fatalf("DELETE session = %q, want session-1", deleteSession)
	}
	if deleteProtocol != mcp.LatestProtocolVersion {
		t.Fatalf("DELETE protocol version = %q, want %q", deleteProtocol, mcp.LatestProtocolVersion)
	}
}

func TestListToolsSendsSessionAndCustomHeaders(t *testing.T) {
	var mu sync.Mutex
	seenSession := ""
	seenAuth := ""
	seenCustom := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch env.Method {
		case mcp.MethodInitialize:
			w.Header().Set("Mcp-Session-Id", "session-2")
			initializeReply(w, env.ID)
		case mcp.NotificationInitialized:
			w.WriteHeader(http.StatusAccepted)
		case mcp.MethodToolsList:
			mu.Lock()
			seenSession = r.Header.Get("Mcp-Session-Id")
			seenAuth = r.Header.Get("Authorization")
			seenCustom = r.Header.Get("X-Endmin-Test")
			mu.Unlock()
			writeJSONResult(w, env.ID, `{"tools":[{"name":"search","description":"find things","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}]}`)
		default:
			t.Errorf("unexpected method %q", env.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, map[string]string{
		"Authorization": "Bearer secret",
		"X-Endmin-Test": "present",
	}, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize() = %v", err)
	}
	tools, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools() = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "search" || tools[0].Description != "find things" || !tools[0].Annotations.ReadOnly || string(tools[0].InputSchema) != `{"type":"object"}` {
		t.Fatalf("tools = %+v, want search tool with schema and read-only annotation", tools)
	}
	mu.Lock()
	defer mu.Unlock()
	if seenSession != "session-2" || seenAuth != "Bearer secret" || seenCustom != "present" {
		t.Fatalf("headers = session %q auth %q custom %q, want session-2, Bearer secret, present", seenSession, seenAuth, seenCustom)
	}
}

func TestCallToolDecodesJSONResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if env.Method != mcp.MethodToolsCall {
			t.Errorf("method = %q, want %q", env.Method, mcp.MethodToolsCall)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(env.Params, &params); err != nil {
			t.Errorf("decode call params: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if params.Name != "echo" || string(params.Arguments) != `{"text":"hi"}` {
			t.Errorf("params = %+v, want echo with arguments", params)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSONResult(w, env.ID, `{"content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]}`)
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool() = %v", err)
	}
	if result.Text != "one\ntwo" || result.IsError {
		t.Fatalf("result = %+v, want joined text blocks and no error flag", result)
	}
}

func TestCallToolPreservesResultErrorFlag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSONResult(w, env.ID, `{"content":[{"type":"text","text":"failed"}],"isError":true}`)
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "fail", nil)
	if err != nil {
		t.Fatalf("CallTool() = %v", err)
	}
	if !result.IsError || result.Text != "failed" {
		t.Fatalf("result = %+v, want error flag and failed text", result)
	}
}

func TestCallToolParsesSSEResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch env.Method {
		case mcp.MethodInitialize:
			initializeReply(w, env.ID)
		case mcp.NotificationInitialized:
			w.WriteHeader(http.StatusAccepted)
		case mcp.MethodToolsCall:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": keep-alive\n\n")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":9999,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"wrong\"}]}}\n\n")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":"+string(env.ID)+",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"streamed\"}]}}\n\n")
		default:
			t.Errorf("unexpected method %q", env.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	if err := client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "stream", nil)
	if err != nil {
		t.Fatalf("CallTool() = %v", err)
	}
	if result.Text != "streamed" {
		t.Fatalf("result text = %q, want streamed", result.Text)
	}
}

func TestCallToolIgnoresServerRequestWithMatchingID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if env.Method != mcp.MethodToolsCall {
			t.Errorf("method = %q, want %q", env.Method, mcp.MethodToolsCall)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":"+string(env.ID)+",\"method\":\"ping\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":"+string(env.ID)+",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"real\"}]}}\n\n")
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "pingcheck", nil)
	if err != nil {
		t.Fatalf("CallTool() = %v", err)
	}
	if result.Text != "real" {
		t.Fatalf("result text = %q, want real", result.Text)
	}
}

func TestCallToolReturnsJSONRPCError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeRPCError(w, env.ID, mcp.CodeInvalidParams, "bad arguments")
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	_, err = client.CallTool(context.Background(), "broken", nil)
	var rpcErr *mcp.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("CallTool() error = %v, want *mcp.Error", err)
	}
	if rpcErr.Code != mcp.CodeInvalidParams || rpcErr.Message != "bad arguments" {
		t.Fatalf("rpc error = %+v, want code %d and message bad arguments", rpcErr, mcp.CodeInvalidParams)
	}
}

func TestRequestReturnsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	_, err = client.ListTools(context.Background())
	var httpErr *streamhttp.HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("ListTools() error = %v, want *streamhttp.HTTPError", err)
	}
	if httpErr.StatusCode != http.StatusInternalServerError || httpErr.Body != "upstream down" {
		t.Fatalf("HTTPError = %+v, want status 500 and body upstream down", httpErr)
	}
}

func TestCallToolFailsWhenEventStreamHasNoResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
	}))
	defer server.Close()
	client, err := streamhttp.New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	_, err = client.CallTool(context.Background(), "quiet", nil)
	if !errors.Is(err, streamhttp.ErrNoResponse) {
		t.Fatalf("CallTool() error = %v, want ErrNoResponse", err)
	}
}

func TestNewValidatesEndpoint(t *testing.T) {
	for _, endpoint := range []string{"ftp://example.com/mcp", "http://", "://bad", "file:///tmp/mcp"} {
		if client, err := streamhttp.New(endpoint, nil, http.DefaultClient); err == nil {
			t.Errorf("New(%q) = %v, nil; want error", endpoint, client)
		}
	}
	client, err := streamhttp.New("https://example.com/mcp", nil, nil)
	if err != nil || client == nil {
		t.Fatalf("New(https URL) = %v, %v; want client", client, err)
	}
}
