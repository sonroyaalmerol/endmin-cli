package toolloop_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// A worker's provider that starts to answer and then goes silent.
func TestALoopNoticesAProviderThatGoesSilent(t *testing.T) {
	var requests, signs atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Let me\"}}]}\n\n"); err != nil {
			return
		}
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	loop := &toolloop.Loop{
		Client: &llm.Client{
			Providers:         map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)}},
			Keys:              testkit.Keys{"test": "k"},
			StreamIdleTimeout: 50 * time.Millisecond,
		},
		Model: spec.ModelRef{Provider: "test", ID: "m"}, Stage: spec.StageOperate, Prompt: "task",
		Workspace: t.TempDir(), Builtins: []string{}, OnAlive: func() { signs.Add(1) },
	}
	started := time.Now()
	_, err := loop.Run(t.Context())
	if !errors.Is(err, llm.ErrStreamIdle) || failover.Classify(err) != failover.Provider {
		t.Fatalf("err = %v (%v), want an idle stream the next model can make up for", err, failover.Classify(err))
	}
	if time.Since(started) > 30*time.Second || requests.Load() < 2 || signs.Load() < 2 {
		t.Fatalf("%d requests, %d signs of life in %s", requests.Load(), signs.Load(), time.Since(started))
	}
}

// BenchmarkStreamDeltas is a streamed answer of 1000 deltas, read and handed
// to the caller one by one; divide by 1000 for one delta.
func BenchmarkStreamDeltas(b *testing.B) {
	var body strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&body, "data: {\"choices\":[{\"delta\":{\"content\":\"token %d \"}}]}\n\n", i)
	}
	body.WriteString("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	payload := body.String()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, payload); err != nil {
			return
		}
	}))
	defer srv.Close()
	client := &llm.Client{Providers: map[string]spec.Provider{"p": {BaseURL: srv.URL}}, Keys: testkit.Keys{"p": "k"}}
	req := llm.ChatRequest{Provider: "p", Model: "m", Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := client.Stream(b.Context(), req, func(llm.Delta) {}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLongConversationTurn is one turn of a long conversation: 120
// messages, about 200 KiB, gated and encoded for the provider.
func BenchmarkLongConversationTurn(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		if _, err := io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`); err != nil {
			return
		}
	}))
	defer srv.Close()
	messages := []llm.Message{{Role: "system", Content: strings.Repeat("You are a careful engineer. ", 200)}}
	for i := range 40 {
		messages = append(messages,
			llm.Message{Role: "user", Content: fmt.Sprintf("step %d: read the parser", i)},
			llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(i), Name: "read_file", Arguments: `{"path":"parser.go"}`}}},
			llm.Message{Role: "tool", ToolCallID: fmt.Sprint(i), Content: strings.Repeat("func parse(input string) (Node, error) { return nil, nil }\n", 80)})
	}
	client := &llm.Client{Providers: map[string]spec.Provider{"p": {BaseURL: srv.URL}}, Keys: testkit.Keys{"p": "k"}}
	req := llm.ChatRequest{Provider: "p", Model: "m", Messages: messages}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := client.Complete(b.Context(), req); err != nil {
			b.Fatal(err)
		}
	}
}
