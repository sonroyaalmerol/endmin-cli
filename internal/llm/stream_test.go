package llm_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

func TestStreamSeparatesCallsThatShareAnIndex(t *testing.T) {
	srv, hts := newServer(t)
	srv.handler = sseReply(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_b","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"b\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	client, _ := testClient(t, hts.URL, nil)
	response, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.ToolCalls) != 2 || response.ToolCalls[0].Arguments != `{"path":"a"}` || response.ToolCalls[1].Arguments != `{"path":"b"}` {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
}
