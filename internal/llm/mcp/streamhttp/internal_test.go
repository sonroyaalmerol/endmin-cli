package streamhttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func requestID(t *testing.T, r *http.Request) json.RawMessage {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read body: %v", err)
		return json.RawMessage(`0`)
	}
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Errorf("decode body: %v", err)
		return json.RawMessage(`0`)
	}
	return env.ID
}

func jsonSizeServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := `{"jsonrpc":"2.0","id":` + string(requestID(t, r)) + `,"result":{"content":[{"type":"text","text":"ok"}]}}`
		w.Header().Set("Content-Type", contentTypeJSON)
		_, _ = io.WriteString(w, prefix+strings.Repeat(" ", size-len(prefix)))
	}))
}

func sseSizeServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "data: "
		payload := `{"jsonrpc":"2.0","id":` + string(requestID(t, r)) + `,"result":{"content":[{"type":"text","text":"ok"}]}}`
		line := prefix + payload + strings.Repeat(" ", size-2-len(prefix)-len(payload))
		w.Header().Set("Content-Type", contentTypeSSE)
		_, _ = io.WriteString(w, line+"\n\n")
	}))
}

func TestCallToolAcceptsJSONResponseAtBodyLimit(t *testing.T) {
	server := jsonSizeServer(t, maxBodyBytes)
	defer server.Close()
	client, err := New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "big", nil)
	if err != nil {
		t.Fatalf("CallTool() = %v, want response of %d bytes accepted", err, maxBodyBytes)
	}
	if result.Text != "ok" {
		t.Fatalf("result text = %q, want ok", result.Text)
	}
}

func TestCallToolRejectsJSONResponseOverBodyLimit(t *testing.T) {
	server := jsonSizeServer(t, maxBodyBytes+1)
	defer server.Close()
	client, err := New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	_, err = client.CallTool(context.Background(), "big", nil)
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("CallTool() error = %v, want ErrResponseTooLarge", err)
	}
}

func TestCallToolAcceptsSSEResponseAtBodyLimit(t *testing.T) {
	server := sseSizeServer(t, maxBodyBytes)
	defer server.Close()
	client, err := New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	result, err := client.CallTool(context.Background(), "big", nil)
	if err != nil {
		t.Fatalf("CallTool() = %v, want response of %d bytes accepted", err, maxBodyBytes)
	}
	if result.Text != "ok" {
		t.Fatalf("result text = %q, want ok", result.Text)
	}
}

func TestCallToolRejectsSSEResponseOverBodyLimit(t *testing.T) {
	server := sseSizeServer(t, maxBodyBytes+1)
	defer server.Close()
	client, err := New(server.URL, nil, server.Client())
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	_, err = client.CallTool(context.Background(), "big", nil)
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("CallTool() error = %v, want ErrResponseTooLarge", err)
	}
}
