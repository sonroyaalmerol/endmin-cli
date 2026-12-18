package worker_test

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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
	cfg := worker.Config{
		Role:         spec.Technician,
		Client:       client,
		Models:       []string{"test/busy", "test/worker"},
		SystemPrompt: prompt.Content("You are a worker."),
		Tools:        []toolkit.Tool{uptime},
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
	}
	var updates []string
	output, model, err := worker.Run(t.Context(), cfg, "Is web-1 up?", func(text string) { updates = append(updates, text) })
	if err != nil {
		t.Fatal(err)
	}
	result := worker.Report(model, output)
	if result.IsError || !strings.Contains(result.Text, "test/worker finished with outcome done") || !strings.Contains(result.Text, "web-1 is up 3 days") {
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
	if !strings.Contains(strings.Join(updates, "\n"), "→ uptime {") {
		t.Fatalf("updates = %q", updates)
	}
}

// workerMetrics records the failover and tool events of one worker run, with
// the scope each event carried.
type workerMetrics struct {
	mu       sync.Mutex
	failover []metrics.FailoverRecord
	scopes   []metrics.CallScope
}

func (m *workerMetrics) scope(ctx context.Context) {
	m.scopes = append(m.scopes, metrics.ScopeFromContext(ctx))
}

func (m *workerMetrics) RecordCall(ctx context.Context, _ metrics.CallRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope(ctx)
}

func (m *workerMetrics) RecordRetry(context.Context, metrics.RetryRecord) {}

func (m *workerMetrics) RecordFailover(ctx context.Context, r metrics.FailoverRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope(ctx)
	m.failover = append(m.failover, r)
}

func (m *workerMetrics) RecordCompaction(ctx context.Context, _ metrics.CompactionRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope(ctx)
}

func (m *workerMetrics) RecordToolCall(ctx context.Context, _ metrics.ToolRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope(ctx)
}
func (m *workerMetrics) RecordEvent(context.Context, metrics.HarnessEvent) {}
func (m *workerMetrics) RecordRunInfo(context.Context, metrics.RunInfo)    {}
func (m *workerMetrics) RecordCacheTransition(context.Context, metrics.CacheTransition) {
}

func TestWorkerRunWiresFailoverMetricsAndScopesThemToRoleAndStage(t *testing.T) {
	srv, _, _ := provider(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      keys{},
	}
	rec := &workerMetrics{}
	cfg := worker.Config{
		Role:         spec.Technician,
		Client:       client,
		Models:       []string{"test/busy", "test/worker"},
		SystemPrompt: prompt.Content("You are a worker."),
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
		Metrics:      rec,
	}
	if _, model, err := worker.Run(t.Context(), cfg, "Is web-1 up?", nil); err != nil || model != "test/worker" {
		t.Fatalf("model = %q, err = %v; want the second candidate after the first was rate limited", model, err)
	}
	if len(rec.failover) != 1 {
		t.Fatalf("failover records = %d, want 1 after jumping from the rate-limited model", len(rec.failover))
	}
	if got := rec.failover[0]; got.FromModel != "busy" || got.ToModel != "worker" || got.Reason == "" {
		t.Fatalf("failover record = %+v, want busy -> worker with a reason", got)
	}
	base := metrics.CallScope{Role: string(spec.Technician), Stage: string(spec.StageOperate)}
	loopScope := base
	loopScope.Operation = "worker_loop"
	sawLoop := false
	for _, scope := range rec.scopes {
		if scope == base {
			continue
		}
		if scope != loopScope {
			t.Fatalf("scope = %+v, want %+v or %+v", scope, base, loopScope)
		}
		sawLoop = true
	}
	if !sawLoop {
		t.Fatalf("scopes = %+v, want the loop's events scoped with operation worker_loop", rec.scopes)
	}
}

func TestAnAgyWorkerRunsInTheHostsAgentLoop(t *testing.T) {
	var ran string
	cfg := worker.Config{
		Role: spec.Technician, Models: []string{"antigravity/gemini-x"}, Client: &llm.Client{}, Stage: spec.StageOperate,
		Tools: []toolkit.Tool{{Spec: adapter.ToolSpec{Name: "uptime"}}},
		AgentLoop: func(_ context.Context, model string, loop *toolloop.Loop) (spec.StageOutput, error) {
			ran = model + " " + loop.Tools[0].Name
			return spec.StageOutput{Outcome: spec.OutcomeDone}, nil
		},
	}
	if _, model, err := worker.Run(t.Context(), cfg, "task", nil); err != nil || model != "antigravity/gemini-x" || ran != "antigravity/gemini-x uptime" {
		t.Fatalf("model = %q, ran = %q, err = %v", model, ran, err)
	}
	cfg.AgentLoop = nil
	if _, _, err := worker.Run(t.Context(), cfg, "task", nil); err == nil {
		t.Fatal("an agy worker ran without the host's agent loop")
	}
}

func TestAnAgyWorkerHandsTheAgentLoopTheWorkerScope(t *testing.T) {
	var scope metrics.CallScope
	cfg := worker.Config{
		Role: spec.Technician, Models: []string{"antigravity/gemini-x"}, Client: &llm.Client{}, Stage: spec.StageOperate,
		AgentLoop: func(ctx context.Context, _ string, _ *toolloop.Loop) (spec.StageOutput, error) {
			scope = metrics.ScopeFromContext(ctx)
			return spec.StageOutput{Outcome: spec.OutcomeDone}, nil
		},
	}
	if _, _, err := worker.Run(t.Context(), cfg, "task", nil); err != nil {
		t.Fatal(err)
	}
	want := metrics.CallScope{Role: string(spec.Technician), Stage: string(spec.StageOperate), Operation: "worker_loop"}
	if scope != want {
		t.Fatalf("agent loop scope = %+v, want %+v", scope, want)
	}
}

func TestAPoolFallsBackToTheOneItInherits(t *testing.T) {
	const api, agy = "ollama-cloud/deepseek-v4.1-flash", "antigravity/gemini-x"
	for name, tc := range map[string]struct {
		roles map[spec.Role][]string
		want  []string
	}{
		"its own":                      {map[spec.Role][]string{spec.LinuxTechnician: {agy}, spec.Technician: {api}}, []string{agy}},
		"the technician's":             {map[spec.Role][]string{spec.Technician: {api}, spec.Implementer: {agy}}, []string{api}},
		"the implementer's":            {map[spec.Role][]string{spec.Implementer: {agy, api}}, []string{agy, api}},
		"never the primary's":          {map[spec.Role][]string{spec.Primary: {api}}, nil},
		"past what cannot be a worker": {map[spec.Role][]string{spec.LinuxTechnician: {"custom/agent", "broken", "openai/*"}, spec.Technician: {api}}, []string{api}},
	} {
		models := spec.ModelConfig{Roles: tc.roles, Providers: map[string]spec.Provider{"custom": {Kind: spec.ProviderKindACP}}}
		if got := worker.Chain(models, spec.LinuxTechnician); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
