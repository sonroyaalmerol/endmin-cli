package delegate_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/delegate"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/toolkit"
)

type keys struct{}

func (keys) APIKey(context.Context, string) (string, error) { return "test-key", nil }

// provider answers as an OpenAI-compatible API: model "busy" is over quota,
// and model "worker" calls the uptime tool once and then submits a report.
func provider(t *testing.T) (*httptest.Server, *[]string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var models, bodies []string
	turns := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var request struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
		}
		mu.Lock()
		models = append(models, request.Model)
		bodies = append(bodies, string(body))
		turn := turns
		if request.Model == "worker" {
			turns++
		}
		mu.Unlock()
		if request.Model == "busy" {
			w.WriteHeader(http.StatusTooManyRequests)
			if _, err := io.WriteString(w, `{"error":{"message":"rate limit exceeded"}}`); err != nil {
				t.Error(err)
			}
			return
		}
		reply := testkit.LLMToolCall("call_1", "uptime", `{"target":"web-1"}`)
		if turn > 0 {
			reply = testkit.LLMSubmit("## Findings\nweb-1 is up 3 days.\n\n## Changes\nNone.\n\n## Next\nNothing.\n", "done")
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &models, &bodies
}

func TestTheWorkerDoesTheTaskWithItsToolsAndFailsOver(t *testing.T) {
	srv, models, bodies := provider(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      keys{},
	}
	var ran []string
	uptime := toolkit.Tool{
		Spec: adapter.ToolSpec{Name: "uptime", Description: "uptime of a target", Parameters: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)},
		Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			ran = append(ran, string(params))
			return toolkit.Fail("web-1 refused: read the manual first"), nil
		},
	}
	tool := delegate.Tool(delegate.Config{
		Spec:         adapter.ToolSpec{Name: "ops_worker"},
		Client:       client,
		Models:       []spec.ModelRef{{Provider: "test", ID: "busy"}, {Provider: "test", ID: "worker"}},
		SystemPrompt: "You are a worker.",
		Tools:        []toolkit.Tool{uptime},
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
	})
	var updates []string
	result, err := tool.Run(t.Context(), json.RawMessage(`{"task":"Is web-1 up?"}`), func(text string) { updates = append(updates, text) })
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "Worker worker finished with outcome done") || !strings.Contains(result.Text, "web-1 is up 3 days") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if len(ran) != 1 || !strings.Contains(ran[0], "web-1") {
		t.Fatalf("the worker's tool ran %v", ran)
	}
	if last := (*bodies)[len(*bodies)-1]; !strings.Contains(last, "error: web-1 refused: read the manual first") {
		t.Fatalf("the worker was not told its tool call failed:\n%s", last)
	}
	if (*models)[0] != "busy" || (*models)[len(*models)-1] != "worker" {
		t.Fatalf("models asked: %v, want busy first and then the next worker", *models)
	}
	if !strings.Contains(strings.Join(updates, "\n"), "worker worker: uptime") {
		t.Fatalf("updates = %q", updates)
	}
}

func TestModelsSkipsAgentBackends(t *testing.T) {
	models := spec.ModelConfig{
		Providers: map[string]spec.Provider{"ollama-cloud": {}},
		Roles:     map[spec.Role][]string{spec.Implementer: {"antigravity/gemini-4-neon-medium", "ollama-cloud/deepseek-v4.1-flash", "broken"}},
	}
	got := delegate.Models(models, spec.Implementer)
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("Models = %v", got)
	}
}
