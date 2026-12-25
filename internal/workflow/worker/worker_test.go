package worker_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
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
		Spec: adapter.ToolSpec{Name: "uptime", Description: prompt.Content("uptime of a target"), Parameters: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)},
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
	result, err := worker.Report(model, output)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "test/worker finished with outcome done") || !strings.Contains(result.Text, "web-1 is up 3 days") {
		t.Fatalf("result:\n%s", result.Text)
	}
	output.Value = json.RawMessage(`{"next":["restart web-1"]}`)
	if result, err := worker.Report(model, output); err != nil || !strings.HasSuffix(result.Text, "## Next\n- restart web-1") {
		t.Fatalf("result = %q (%v), want the typed value rendered as a Next section at its end", result.Text, err)
	}
	output.Value = json.RawMessage(`{"next":`)
	if _, err := worker.Report(model, output); err == nil {
		t.Fatal("a value that is not JSON was reported, want an error")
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
	retries  []metrics.RetryRecord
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

func (m *workerMetrics) RecordRetry(_ context.Context, r metrics.RetryRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retries = append(m.retries, r)
}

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

var workerAccountSlugs = []string{"default", "work", "me"}

type workerAccounts struct {
	keys map[string]string
}

func (a workerAccounts) APIKey(context.Context, string) (string, error) { return "", llm.ErrNoKey }

func (a workerAccounts) Accounts(string) ([]string, error) { return workerAccountSlugs, nil }

func (a workerAccounts) Credential(_ context.Context, _ string, account string) (llm.Credential, error) {
	if account == "" {
		account = "default"
	}
	key, ok := a.keys[account]
	if !ok {
		return llm.Credential{}, llm.ErrNoKey
	}
	return llm.Credential{Key: key, Account: account}, nil
}

func accountsProvider(t *testing.T, respond func(key, model string, turn int, body string) (int, string)) (*httptest.Server, *[]string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var models, keys []string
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
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		models = append(models, request.Model)
		keys = append(keys, key)
		turn := turns
		status, reply := respond(key, request.Model, turn, string(body))
		if status == http.StatusOK {
			turns++
		}
		mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		if _, err := io.WriteString(w, reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &models, &keys
}

func uptimeTool() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{Name: "uptime", Description: prompt.Content("uptime of a target"), Parameters: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)},
		Run: func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error) {
			return adapter.ToolResult{Text: "web-1 is up 3 days"}, nil
		},
	}
}

func TestAWorkerExhaustsEveryAccountBeforeMovingToAnotherModel(t *testing.T) {
	srv, models, _ := accountsProvider(t, func(key, model string, turn int, body string) (int, string) {
		switch key {
		case "key-default":
			return http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`
		case "key-work":
			return http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`
		}
		if model != "worker" {
			return http.StatusTooManyRequests, `{"error":{"message":"unexpected model"}}`
		}
		if turn == 0 {
			return http.StatusOK, testkit.LLMToolCall("call_1", "uptime", `{"target":"web-1"}`)
		}
		return http.StatusOK, testkit.LLMSubmit("## Findings\nweb-1 is up.\n\n## Changes\nNone.\n\n## Next\nNothing.\n", "done")
	})
	source := workerAccounts{keys: map[string]string{"default": "key-default", "work": "key-work", "me": "key-me"}}
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      source,
		Accounts:  source,
	}
	rec := &workerMetrics{}
	var switches, providers []string
	cfg := worker.Config{
		Role:         spec.Technician,
		Client:       client,
		Models:       []string{"test/worker", "test/second"},
		SystemPrompt: prompt.Content("You are a worker."),
		Tools:        []toolkit.Tool{uptimeTool()},
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
		Metrics:      rec,
		OnAccount: func(provider, from, to, reason string) {
			providers = append(providers, provider)
			switches = append(switches, from+"->"+to+":"+reason)
		},
	}
	output, model, err := worker.Run(t.Context(), cfg, "Is web-1 up?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if model != "test/worker" || output.Outcome != spec.OutcomeDone {
		t.Fatalf("model = %q, outcome = %q, want test/worker done", model, output.Outcome)
	}
	for _, asked := range *models {
		if asked != "worker" {
			t.Fatalf("models asked = %v, want only worker before its accounts were exhausted", *models)
		}
	}
	if len(switches) != 2 || !strings.HasPrefix(switches[0], "default->work:") || !strings.HasPrefix(switches[1], "work->me:") {
		t.Fatalf("account switches = %v, want default->work then work->me", switches)
	}
	if len(providers) != 2 || providers[0] != "test" || providers[1] != "test" {
		t.Fatalf("account switch providers = %v, want test twice", providers)
	}
	if len(rec.failover) != 0 {
		t.Fatalf("failover records = %d, want none when an account of the same model succeeded", len(rec.failover))
	}
	if len(rec.retries) != 2 {
		t.Fatalf("retry records = %d, want one per account switch", len(rec.retries))
	}
	for i, retry := range rec.retries {
		if retry.Reason != "account" || retry.Provider != "test" || retry.RequestModel != "test/worker" || retry.Attempt != i+1 {
			t.Fatalf("retry record %d = %+v, want reason account, provider test, model test/worker, attempt %d", i, retry, i+1)
		}
	}
}

func TestAWorkerMovesToTheNextModelAfterEveryAccountFails(t *testing.T) {
	srv, models, keys := accountsProvider(t, func(_, model string, turn int, _ string) (int, string) {
		if model == "worker" {
			return http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`
		}
		if turn == 0 {
			return http.StatusOK, testkit.LLMToolCall("call_1", "uptime", `{"target":"web-1"}`)
		}
		return http.StatusOK, testkit.LLMSubmit("## Findings\nweb-1 is up.\n\n## Changes\nNone.\n\n## Next\nNothing.\n", "done")
	})
	source := workerAccounts{keys: map[string]string{"default": "key-default", "work": "key-work", "me": "key-me"}}
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      source,
		Accounts:  source,
	}
	rec := &workerMetrics{}
	var switches []string
	cfg := worker.Config{
		Role:         spec.Technician,
		Client:       client,
		Models:       []string{"test/worker", "test/second"},
		SystemPrompt: prompt.Content("You are a worker."),
		Tools:        []toolkit.Tool{uptimeTool()},
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
		Metrics:      rec,
		OnAccount: func(_, from, to, reason string) {
			switches = append(switches, from+"->"+to+":"+reason)
		},
	}
	output, model, err := worker.Run(t.Context(), cfg, "Is web-1 up?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if model != "test/second" || output.Outcome != spec.OutcomeDone {
		t.Fatalf("model = %q, outcome = %q, want test/second done after every account of worker failed", model, output.Outcome)
	}
	if len(switches) != 2 || !strings.HasPrefix(switches[0], "default->work:") || !strings.HasPrefix(switches[1], "work->me:") {
		t.Fatalf("account switches = %v, want default->work then work->me", switches)
	}
	if len(rec.retries) != 2 {
		t.Fatalf("retry records = %d, want one per account switch of the first model", len(rec.retries))
	}
	for i, retry := range rec.retries {
		if retry.Reason != "account" || retry.RequestModel != "test/worker" || retry.Attempt != i+1 {
			t.Fatalf("retry record %d = %+v, want reason account, model test/worker, attempt %d", i, retry, i+1)
		}
	}
	if len(rec.failover) != 1 || rec.failover[0].FromModel != "worker" || rec.failover[0].ToModel != "second" {
		t.Fatalf("failover records = %+v, want one worker -> second", rec.failover)
	}
	var workerKeys []string
	for i, asked := range *models {
		if asked != "worker" || slices.Contains(workerKeys, (*keys)[i]) {
			continue
		}
		workerKeys = append(workerKeys, (*keys)[i])
	}
	slices.Sort(workerKeys)
	if !slices.Equal(workerKeys, []string{"key-default", "key-me", "key-work"}) {
		t.Fatalf("worker was asked with keys %v in %v, want every account before the next model", workerKeys, *models)
	}
}

func TestAWorkerReportsEveryFailedAccountWhenNoModelWorks(t *testing.T) {
	srv, _, _ := accountsProvider(t, func(string, string, int, string) (int, string) {
		return http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`
	})
	source := workerAccounts{keys: map[string]string{"default": "key-default", "work": "key-work", "me": "key-me"}}
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      source,
		Accounts:  source,
	}
	cfg := worker.Config{
		Role:         spec.Technician,
		Client:       client,
		Models:       []string{"test/worker"},
		SystemPrompt: prompt.Content("You are a worker."),
		Tools:        []toolkit.Tool{uptimeTool()},
		Stage:        spec.StageOperate,
		Workspace:    t.TempDir(),
		MaxTurns:     5,
	}
	_, _, err := worker.Run(t.Context(), cfg, "Is web-1 up?", nil)
	if err == nil {
		t.Fatal("worker.Run succeeded, want every account to fail")
	}
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want *failover.ExhaustedError", err)
	}
	if len(exhausted.Attempts) != 1 || exhausted.Attempts[0].Model != "test/worker" {
		t.Fatalf("attempts = %+v, want one attempt for test/worker", exhausted.Attempts)
	}
	for _, want := range []string{"default rate limited", "work rate limited", "me rate limited"} {
		if !strings.Contains(exhausted.Attempts[0].Reason, want) {
			t.Fatalf("attempt reason = %q, want it to carry %q", exhausted.Attempts[0].Reason, want)
		}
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
		"not the implementer's":        {map[spec.Role][]string{spec.Implementer: {agy, api}}, nil},
		"never home's":                 {map[spec.Role][]string{spec.Home: {api}}, nil},
		"never the orchestrator's":     {map[spec.Role][]string{spec.OpsOrchestrator: {api}}, nil},
		"past what cannot be a worker": {map[spec.Role][]string{spec.LinuxTechnician: {"custom/agent", "broken", "openai/*"}, spec.Technician: {api}}, []string{api}},
	} {
		models := spec.ModelConfig{Roles: tc.roles, Providers: map[string]spec.Provider{"custom": {Kind: spec.ProviderKindACP}}}
		if got := worker.Chain(models, spec.LinuxTechnician); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestAccountSwitchContinuesWorkerAfterToolCall(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		srv, _, sent := accountsProvider(t, func(key, model string, turn int, body string) (int, string) {
			if turn == 0 {
				return http.StatusOK, testkit.LLMToolCall("call_1", "uptime", `{"target":"web-1"}`)
			}
			if key == "key-default" {
				return http.StatusPaymentRequired, `{"error":{"message":"insufficient balance"}}`
			}
			if !strings.Contains(body, "uptime confirmed") {
				t.Error("account switch lost the first tool result")
			}
			if turn == 1 {
				return http.StatusOK, testkit.LLMToolCall("call_2", "uptime", `{"target":"web-2"}`)
			}
			return http.StatusOK, testkit.LLMSubmit("## Findings\nBoth servers are up.\n\n## Changes\nNone.\n\n## Next\nNothing.\n", "done")
		})
		source := workerAccounts{keys: map[string]string{"default": "key-default", "work": "key-work", "me": "key-me"}}
		client := &llm.Client{
			Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)}},
			Keys:      source, Accounts: source,
		}
		tool := uptimeTool()
		var targets []string
		tool.Run = func(_ context.Context, args json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			targets = append(targets, string(args))
			return adapter.ToolResult{Text: "uptime confirmed"}, nil
		}
		cfg := worker.Config{
			Role: spec.Technician, Client: client, Models: []string{"test/worker"},
			Stage: spec.StageOperate, Workspace: t.TempDir(), Tools: []toolkit.Tool{tool}, MaxTurns: 3,
		}
		ctx := t.Context()
		if pinned {
			ctx = llm.WithAccount(ctx, "test", "default")
		}
		out, _, err := worker.Run(ctx, cfg, "Check both servers", nil)
		if pinned {
			if err == nil || len(targets) != 1 || !slices.Equal(*sent, []string{"key-default", "key-default"}) {
				t.Fatalf("pinned worker: targets=%v accounts=%v error=%v", targets, *sent, err)
			}
			continue
		}
		if err != nil || out.Outcome != spec.OutcomeDone || !slices.Equal(*sent, []string{"key-default", "key-default", "key-work", "key-work"}) || !slices.Equal(targets, []string{`{"target":"web-1"}`, `{"target":"web-2"}`}) {
			t.Fatalf("worker: targets=%v accounts=%v error=%v", targets, *sent, err)
		}
	}
}
