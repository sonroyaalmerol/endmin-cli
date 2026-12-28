package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	cachedUsage   = `{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}`
	uncachedUsage = `{"prompt_tokens":100,"completion_tokens":5}`
	// toolTurns tool calls of about 2k tokens each: the newest four turns stay
	// verbatim, so results 1 to 5 are stale.
	toolTurns = 8
	// tightWindow puts the cold target at 13k tokens, about 3k under the
	// history, so two of the five stale results have to go.
	tightWindow = 26_000
)

// fakeClock is a settable clock for the prompt-cache TTL.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type cacheSetup struct {
	usage            string
	window           int
	retention        string
	sessionRetention string
	// ttl, when set, is the idle cache lifetime the provider is configured for.
	ttl     time.Duration
	assume  bool
	learner *agent.CacheLearner
	// usageFor, when set, gives the usage of the nth request instead of usage.
	usageFor func(n int) string
	metrics  metrics.Recorder
	runID    string
}

// coldCacheSession runs a first prompt of toolTurns tool calls, each returning
// about 2k tokens. The cold-cache timer is captured: fire runs it on demand.
func coldCacheSession(t *testing.T, setup cacheSetup) (*fakeCompleter, *agent.Session, *fakeClock, func() int) {
	t.Helper()
	fire, schedule := captureColdTimers()
	clock := &fakeClock{now: time.Unix(1_000_000, 0)}
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		usage := setup.usage
		if setup.usageFor != nil {
			usage = setup.usageFor(n)
		}
		if n <= toolTurns {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: fmt.Sprintf("call-%d", n), Name: "read", Arguments: fmt.Sprintf(`{"path":"a%d.go"}`, n)}},
				FinishReason: "tool_calls",
				Usage:        json.RawMessage(usage),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop", Usage: json.RawMessage(usage)}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 8000)}, nil
	}}
	opts := agent.APIOptions{
		Client:         comp,
		Now:            clock.Now,
		AfterFunc:      schedule,
		CacheRetention: func(string) string { return setup.retention },
		AssumeCache:    func(string) bool { return setup.assume },
		CacheLearner:   setup.learner,
		Metrics:        setup.metrics,
		RunID:          setup.runID,
	}
	if setup.window > 0 {
		opts.ContextWindow = func(string) int { return setup.window }
	}
	if setup.ttl > 0 {
		opts.CacheTTL = func(string) time.Duration { return setup.ttl }
	}
	rt := apiagentNewRuntime(t, opts, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}, CacheRetention: setup.sessionRetention})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	return comp, session, clock, fire
}

// maskedResults returns, in order, whether each tool result of the newest
// request was replayed as the compaction placeholder.
func maskedResults(comp *fakeCompleter) []bool {
	requests := comp.Requests()
	var masked []bool
	for _, message := range requests[len(requests)-1].Messages {
		if message.Role == "tool" {
			masked = append(masked, strings.HasPrefix(message.Content, contextbudget.CompactedOutput))
		}
	}
	return masked
}

func countMasked(masked []bool) int {
	count := 0
	for _, value := range masked {
		if value {
			count++
		}
	}
	return count
}

func promptNext(t *testing.T, session *agent.Session) {
	t.Helper()
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
}

func TestColdPromptCacheMasksJustEnoughStaleOutput(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow})
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	masked := maskedResults(comp)
	if len(masked) != toolTurns {
		t.Fatalf("tool results = %d, want %d", len(masked), toolTurns)
	}
	// Oldest first, and only until the prompt fits: the first two of the five
	// stale results go, the rest and the recent window stay verbatim.
	want := []bool{true, true, false, false, false, false, false, false}
	for i := range want {
		if masked[i] != want[i] {
			t.Fatalf("masked results = %v, want %v", masked, want)
		}
	}
	// The masked results may have carried a memory reminder, so the client has
	// to hear about it the way it hears about any compaction.
	if got := session.CompactionGen(); got != 1 {
		t.Fatalf("CompactionGen = %d, want 1 after masking on a cold cache", got)
	}
}

func TestColdPromptCacheUnderTheTargetKeepsTheHistory(t *testing.T) {
	// The default 128k window puts the target at 64k tokens, far above the
	// 16k history, so a cold cache costs nothing to keep everything.
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage})
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("masked %d results of a history already under the cold target", got)
	}
}

func TestWarmPromptCacheKeepsTheHistory(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow})
	clock.advance(time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("a request inside the cache TTL masked %d results and lost the cache hit", got)
	}
	if got := session.CompactionGen(); got != 0 {
		t.Fatalf("CompactionGen = %d, want 0 on a warm cache", got)
	}
}

func TestLongRetentionKeepsTheCacheWarmForAnHour(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, retention: "long"})
	if got := comp.Requests()[0].CacheRetention; got != "long" {
		t.Fatalf("request retention = %q, want the provider's long retention", got)
	}
	clock.advance(30 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("a long-retention cache 30 minutes idle was treated as cold: %d masked", got)
	}
	clock.advance(61 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a long-retention cache past its hour was treated as warm")
	}
}

func TestSessionLongRetentionKeepsTheCacheWarmForAnHour(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, sessionRetention: "long"})
	if got := comp.Requests()[0].CacheRetention; got != "long" {
		t.Fatalf("request retention = %q, want the session's long retention", got)
	}
	clock.advance(30 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("a session long-retention cache 30 minutes idle was treated as cold: %d masked", got)
	}
	clock.advance(61 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a session long-retention cache past its hour was treated as warm")
	}
}

func TestProviderShortRetentionOverridesTheSessionLongHint(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, retention: "short", sessionRetention: "long"})
	if got := comp.Requests()[0].CacheRetention; got != "short" {
		t.Fatalf("request retention = %q, want the provider's short retention", got)
	}
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a provider short retention 6 minutes idle was treated as warm")
	}
}

func TestProviderNoneRetentionOverridesTheSessionLongHint(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, retention: "none", sessionRetention: "long"})
	if got := comp.Requests()[0].CacheRetention; got != "none" {
		t.Fatalf("request retention = %q, want the provider's none", got)
	}
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a provider without a retention 6 minutes idle was treated as warm")
	}
}

func TestSessionWithoutRetentionHintStaysOnShort(t *testing.T) {
	comp, _, _, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow})
	if got := comp.Requests()[0].CacheRetention; got != "short" {
		t.Fatalf("request retention = %q, want the short default", got)
	}
}

func TestPreparedAPIRuntimeSendsTheSessionLongRetention(t *testing.T) {
	const model = "anthropic/claude-sonnet-4-5"
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		"anthropic": {BaseURL: "https://api.anthropic.com", API: spec.DialectAnthropicMessages, Models: []string{"claude-sonnet-4-5"}},
	}}
	httpDoer := &doer{reply: `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Config: cfg, Secrets: secretSource{"provider/anthropic": "key"}, Doer: httpDoer})
	backend, _, err := registry.Resolve(model)
	if err != nil {
		t.Fatal(err)
	}
	runtimeSpec, err := backend.PrepareRuntime(t.Context(), agent.RuntimeEnv{})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := agent.New(t.Context(), agent.Options{Starter: runtimeSpec.Starter})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(ctx); err != nil {
			t.Errorf("close runtime: %v", err)
		}
	})
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), SystemPrompt: prompt.Content("be brief"), CacheRetention: spec.CacheRetentionLong})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(httpDoer.Bodies())
	if err != nil {
		t.Fatal(err)
	}
	var bodies []struct {
		System []struct {
			CacheControl struct {
				TTL string `json:"ttl"`
			} `json:"cache_control"`
		} `json:"system"`
	}
	if err := json.Unmarshal(raw, &bodies); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(bodies))
	}
	if len(bodies[0].System) == 0 {
		t.Fatal("system blocks = none, want the system prompt block with a cache marker")
	}
	if got := bodies[0].System[len(bodies[0].System)-1].CacheControl.TTL; got != "1h" {
		t.Fatalf("cache_control ttl = %q, want 1h from the long session hint", got)
	}
}

func TestConfiguredCacheTTLKeepsAShortRetentionWarmForItsLifetime(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, ttl: 30 * time.Minute})
	clock.advance(20 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("a cache configured to live 30 minutes was treated as cold after 20 idle: %d masked", got)
	}
	clock.advance(31 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a cache configured to live 30 minutes was treated as warm after 31 idle")
	}
}

func TestUncachedProviderNeverMasksOnIdle(t *testing.T) {
	comp, session, clock, fire := coldCacheSession(t, cacheSetup{usage: uncachedUsage, window: tightWindow})
	if got := fire(); got != 0 {
		t.Fatalf("armed %d cold-cache timers for a provider that never cached", got)
	}
	clock.advance(time.Hour)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 0 {
		t.Fatalf("a provider that never reported a cache had %d results masked on idle", got)
	}
}

func TestAssumedCacheGoesColdWithoutReportedTokens(t *testing.T) {
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: uncachedUsage, window: tightWindow, assume: true})
	clock.advance(6 * time.Minute)
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got == 0 {
		t.Fatal("a provider declared to cache was never treated as cold")
	}
}

func TestIdleCompactionRecordsColdCompaction(t *testing.T) {
	rec := &recordingMetrics{}
	_, session, _, fire := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, metrics: rec, runID: "run-1"})
	if got := fire(); got == 0 {
		t.Fatal("no cold-cache timer was armed after a cached turn")
	}
	compactions := rec.Events("compaction")
	if len(compactions) != 1 {
		t.Fatalf("compaction records = %d, want 1 on idle expiry", len(compactions))
	}
	record, ok := compactions[0].data.(metrics.CompactionRecord)
	if !ok || record.Trigger != "cold_cache" || record.TokensSaved <= 0 {
		t.Fatalf("compaction record = %+v, want a cold_cache compaction that saved tokens", compactions[0].data)
	}
	if compactions[0].scope.RunID != "run-1" || compactions[0].scope.SessionID != session.ID() {
		t.Fatalf("scope = %+v, want run-1 and session %s", compactions[0].scope, session.ID())
	}
}

func TestIdleSessionCompactsWhenTheCacheExpires(t *testing.T) {
	comp, session, _, fire := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow})
	if got := fire(); got == 0 {
		t.Fatal("no cold-cache timer was armed after a cached turn")
	}
	// The compaction reaches the host as an ACP notification, asynchronously.
	deadline := time.Now().Add(30 * time.Second)
	for session.CompactionGen() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := session.CompactionGen(); got != 1 {
		t.Fatalf("CompactionGen = %d, want the idle compaction reported at expiry", got)
	}
	// The clock has not moved, so the next request does not see a cold cache
	// itself: the history it sends was already trimmed by the timer.
	promptNext(t, session)
	if got := countMasked(maskedResults(comp)); got != 2 {
		t.Fatalf("masked %d results, want the 2 the expiry timer trimmed", got)
	}
	if got := session.CompactionGen(); got != 1 {
		t.Fatalf("CompactionGen = %d, want no second compaction", got)
	}
}
