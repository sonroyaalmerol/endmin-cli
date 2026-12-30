package llm_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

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
	must.OK(t, err)
	if len(response.ToolCalls) != 2 || response.ToolCalls[0].Arguments != `{"path":"a"}` || response.ToolCalls[1].Arguments != `{"path":"b"}` {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
}

func TestStreamAllowsRepeatedMetadataBeyondResponseLimit(t *testing.T) {
	srv, hts := newServer(t)
	event := `{"model":"` + strings.Repeat("m", 1024) + `","choices":[{"delta":{"content":"x"}}]}`
	chunks := make([]string, 8192)
	for i := range chunks {
		chunks[i] = event
	}
	srv.handler = sseReply(t, chunks...)
	client, _ := testClient(t, hts.URL, nil)
	got, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
	if err != nil || got.Content != strings.Repeat("x", len(chunks)) {
		t.Fatalf("received %d bytes, err=%v", len(got.Content), err)
	}
}

func TestStreamRejectsOversizedOutputWithoutRetry(t *testing.T) {
	part := strings.Repeat("x", 1<<20)
	events := make([]string, 9)
	for i := range events {
		events[i] = `{"choices":[{"delta":{"reasoning_content":"` + part + `"}}]}`
	}
	for _, chunks := range [][]string{
		{strings.Repeat(part, 9)},
		events,
	} {
		srv, hts := newServer(t)
		srv.handler = sseReply(t, chunks...)
		client, delays := testClient(t, hts.URL, nil)
		_, err := client.Stream(t.Context(), llm.ChatRequest{Provider: "test", Model: "m"}, nil)
		if !errors.Is(err, llm.ErrResponseTooLarge) || srv.count() != 1 || len(*delays) != 0 {
			t.Fatalf("err=%v calls=%d delays=%v", err, srv.count(), *delays)
		}
	}
}
