package mcpbridge_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/mcpbridge"
)

func TestToolsReturnsServerSchemaAndCallsServer(t *testing.T) {
	mgr := mockManager(t)
	bridged, err := mcpbridge.Tools(t.Context(), mgr, []string{"mcp:mock:echo"})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(bridged) != 1 {
		t.Fatalf("bridged tools = %d; want 1", len(bridged))
	}
	spec := bridged[0].Spec
	if spec.Name != "mcp:mock:echo" {
		t.Fatalf("tool name = %q; want mcp:mock:echo", spec.Name)
	}
	if spec.Description != "Echo arguments" {
		t.Fatalf("tool description = %q; want Echo arguments", spec.Description)
	}
	if string(spec.Parameters) != `{"type":"object","properties":{"text":{"type":"string"}}}` {
		t.Fatalf("tool parameters = %s; want server schema", spec.Parameters)
	}
	if spec.ExecutionMode != adapter.ExecutionSequential || spec.OnlyReads() {
		t.Fatalf("execution mode = %q, OnlyReads = %t; want mutating sequential tool", spec.ExecutionMode, spec.OnlyReads())
	}
	result, err := bridged[0].Run(t.Context(), json.RawMessage(`{"text":"hi"}`), nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Text != `echo:{"text":"hi"}` || result.IsError {
		t.Fatalf("result = %+v; want echo of arguments without error", result)
	}
}

func TestToolsRejectsToolMissingFromServer(t *testing.T) {
	mgr := mockManager(t)
	_, err := mcpbridge.Tools(t.Context(), mgr, []string{"mcp:mock:missing"})
	if !errors.Is(err, mcpbridge.ErrToolNotFound) {
		t.Fatalf("Tools error = %v; want ErrToolNotFound", err)
	}
}

func TestToolsRejectsInvalidToolName(t *testing.T) {
	mgr := mockManager(t)
	_, err := mcpbridge.Tools(t.Context(), mgr, []string{"mcp:mock"})
	if !errors.Is(err, mcpbridge.ErrInvalidToolName) {
		t.Fatalf("Tools error = %v; want ErrInvalidToolName", err)
	}
}

func TestToolsPropagatesErrorResult(t *testing.T) {
	mgr := mockManager(t)
	bridged, err := mcpbridge.Tools(t.Context(), mgr, []string{"mcp:mock:problem"})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	result, err := bridged[0].Run(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Run error = %v; want error result propagated without transport error", err)
	}
	if !result.IsError || result.Text != "tool failed" {
		t.Fatalf("result = %+v; want IsError with tool failed text", result)
	}
}

func TestToolsPropagatesCallError(t *testing.T) {
	mgr := mockManager(t)
	bridged, err := mcpbridge.Tools(t.Context(), mgr, []string{"mcp:mock:broken"})
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	_, err = bridged[0].Run(t.Context(), json.RawMessage(`{}`), nil)
	var rpcErr *mcp.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("Run error = %v; want *mcp.Error from server", err)
	}
	if rpcErr.Message != "server exploded" {
		t.Fatalf("Run error message = %q; want server exploded", rpcErr.Message)
	}
}

type capabilities struct{}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    capabilities `json:"capabilities"`
	ServerInfo      serverInfo   `json:"serverInfo"`
}

type toolsResult struct {
	Tools []mcp.Tool `json:"tools"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content []contentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *mcp.Error      `json:"error,omitempty"`
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func mockManager(t *testing.T) *external.Manager {
	t.Helper()
	tools := []mcp.Tool{
		{Name: "echo", Description: "Echo arguments", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)},
		{Name: "problem", Description: "Returns an error result", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "broken", Description: "Returns a protocol error", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode mcp request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		response := rpcResponse{JSONRPC: "2.0", ID: req.ID}
		switch req.Method {
		case mcp.MethodInitialize:
			response.Result = marshalInitialize(t, mcp.LatestProtocolVersion, serverInfo{Name: "mock", Version: "1"})
		case mcp.MethodToolsList:
			response.Result = marshalTools(t, tools)
		case mcp.MethodToolsCall:
			var call struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &call); err != nil {
				t.Errorf("decode mcp tool call: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch call.Name {
			case "echo":
				response.Result = marshalCall(t, callResult{Content: []contentBlock{{Type: "text", Text: "echo:" + string(call.Arguments)}}})
			case "problem":
				response.Result = marshalCall(t, callResult{Content: []contentBlock{{Type: "text", Text: "tool failed"}}, IsError: true})
			case "broken":
				response.Error = &mcp.Error{Code: -32603, Message: "server exploded"}
			default:
				response.Error = &mcp.Error{Code: -32602, Message: "unknown tool " + call.Name}
			}
		default:
			response.Error = &mcp.Error{Code: mcp.CodeMethodNotFound, Message: "unknown method " + req.Method}
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Errorf("marshal mcp response: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			t.Errorf("write mcp response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": {URL: server.URL},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	return mgr
}

func marshalInitialize(t *testing.T, version string, info serverInfo) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(initializeResult{ProtocolVersion: version, ServerInfo: info})
	if err != nil {
		t.Errorf("marshal initialize result: %v", err)
		return nil
	}
	return raw
}

func marshalTools(t *testing.T, tools []mcp.Tool) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(toolsResult{Tools: tools})
	if err != nil {
		t.Errorf("marshal tools result: %v", err)
		return nil
	}
	return raw
}

func marshalCall(t *testing.T, result callResult) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Errorf("marshal call result: %v", err)
		return nil
	}
	return raw
}
