package llm_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	loop := &llm.Loop{
		Client: &llm.Client{
			Providers:         map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)}},
			Keys:              keys{"test": "k"},
			StreamIdleTimeout: 50 * time.Millisecond,
		},
		Model: spec.ModelRef{Provider: "test", ID: "m"}, Stage: spec.StageOperate, Prompt: "task",
		Workspace: t.TempDir(), Builtins: []string{}, OnAlive: func() { signs.Add(1) },
	}
	started := time.Now()
	_, err := loop.Run(t.Context())
	if !errors.Is(err, llm.ErrStreamIdle) || llm.FailoverClassify(err) != llm.FailoverProvider {
		t.Fatalf("err = %v (%v), want an idle stream the next model can make up for", err, llm.FailoverClassify(err))
	}
	if time.Since(started) > 30*time.Second || requests.Load() < 2 || signs.Load() < 2 {
		t.Fatalf("%d requests, %d signs of life in %s", requests.Load(), signs.Load(), time.Since(started))
	}
}
