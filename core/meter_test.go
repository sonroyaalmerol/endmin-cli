package core

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func chunk(text string) agent.Event {
	return agent.Event{Type: agent.EventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: text}}}
}

func TestUsageIsEstimatedWhileTheAgentSaysNothingAndRealOnceItDoes(t *testing.T) {
	var m meter
	now := time.Unix(1_000_000, 0)
	m.observe(agent.Event{Type: agent.EventUsage, Data: acp.UsageUpdate{Used: 1000, Size: 100_000, Meta: &acp.UsageMeta{PromptTokens: 1000, CompletionTokens: 10}}}, "", now)
	m.observe(chunk(string(make([]byte, 400))), "", now)
	usage, _ := m.status(true, now)
	if !usage.Estimated || usage.Context != 1100 || usage.Output != 110 {
		t.Fatalf("while streaming the usage is %+v, want an estimate of 100 tokens more", usage)
	}
	m.observe(agent.Event{Type: agent.EventUsage, Data: acp.UsageUpdate{Used: 1200, Meta: &acp.UsageMeta{PromptTokens: 1200, CompletionTokens: 90}}}, "", now)
	if usage, _ := m.status(true, now); usage.Estimated || usage.Context != 1200 || usage.Input != 2200 || usage.Output != 100 {
		t.Fatalf("after a real report the usage is %+v", usage)
	}
	// A turn that reported its own usage is not counted again at its end.
	m.observe(agent.Event{Type: agent.EventTurnEnd, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 5000, OutputTokens: 500}}}, "", now)
	if usage, _ := m.status(false, now); usage.Input != 2200 {
		t.Fatalf("the turn was counted twice: %+v", usage)
	}
}

func TestAnAgentThatReportsAtTheEndOfATurnGetsItsRealNumbersThen(t *testing.T) {
	var m meter
	now := time.Unix(1_000_000, 0)
	m.observe(agent.Event{Type: agent.EventTurnStart}, "", now)
	m.observe(chunk("some text the model streams"), "", now)
	m.observe(agent.Event{Type: agent.EventTurnEnd, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 5000, OutputTokens: 400, ThoughtTokens: 100}}}, "", now)
	if usage, _ := m.status(false, now); usage.Estimated || usage.Input != 5000 || usage.Output != 500 {
		t.Fatalf("usage = %+v, want agy's own numbers for the turn", usage)
	}
}

func TestObserveUsageSkipsAPISessionSoLLMClientIsNotDoubleCounted(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Registry = agent.NewBackendRegistry(agent.BackendDeps{
			Config:   uniformConfig(),
			Secrets:  testSecrets{},
			LookPath: func(string) (string, error) { return "/bin/agent", nil },
		})
	})
	f.host.sess.setModel("api-prov/api-model")
	f.host.observe(agent.Event{
		Type:      agent.EventUsage,
		SessionID: f.host.SessionID(),
		Data:      acp.UsageUpdate{Used: 100, Size: 200000, Meta: &acp.UsageMeta{PromptTokens: 100, CompletionTokens: 20}},
	})
	if calls := f.host.Metrics().Snapshot().Totals.Calls; calls != 0 {
		t.Fatalf("API session observe recorded %d calls, want 0 so llm.Client stays the sole emitter", calls)
	}
}

func TestObserveUsageSkipsAPISessionByRuntimeKeyFallback(t *testing.T) {
	mgr := newStaticRuntimeManager(t, poolDefaultKey, "api")
	host := newPoolHost(t, mgr)
	host.sess.setModel("zai/glm-5")
	hr, _, err := host.runtimeForModel(t.Context(), "zai/glm-5")
	if err != nil {
		t.Fatal(err)
	}
	host.sess.swap(nil, hr)
	host.observe(agent.Event{
		Type: agent.EventUsage,
		Data: acp.UsageUpdate{Used: 50, Size: 200000, Meta: &acp.UsageMeta{PromptTokens: 50, CompletionTokens: 10}},
	})
	if calls := host.Metrics().Snapshot().Totals.Calls; calls != 0 {
		t.Fatalf("api runtime-key session observe recorded %d calls, want 0 so llm.Client stays the sole emitter", calls)
	}
}

func TestObserveUsageRecordsNonAPISessionCallAndSessionRollup(t *testing.T) {
	f := newFixture(t, nil)
	usage := acp.UsageUpdate{
		Used: 1200,
		Size: 200000,
		Meta: &acp.UsageMeta{
			PromptTokens: 1200, CompletionTokens: 300, ReasoningTokens: 120,
			CacheReadTokens: 400, CacheWriteTokens: 250,
		},
	}
	f.host.observe(agent.Event{Type: agent.EventUsage, SessionID: f.host.SessionID(), Data: usage})
	totals := f.host.Metrics().Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 1200 || totals.CompletionTokens != 300 || totals.ReasoningTokens != 120 || totals.CacheReadTokens != 400 || totals.CacheWriteTokens != 250 {
		t.Fatalf("totals after one ACP usage event = %+v, want 1 call with 1200 prompt, 300 completion, 120 reasoning, 400 cache read, 250 cache write", totals)
	}
	sess, ok := f.host.Metrics().SessionSnapshot(f.host.SessionID())
	if !ok || sess.Calls != 1 || sess.PromptTokens != 1200 || sess.PeakContextTokens != 1200 {
		t.Fatalf("session snapshot = (%+v, %v), want 1 call with 1200 prompt tokens rolled up under the session", sess, ok)
	}
}

func TestTheCacheGoesColdOnlyWhileIdleAndActivityKeepsItWarm(t *testing.T) {
	var m meter
	now := time.Unix(1_000_000, 0)
	m.observe(agent.Event{Type: agent.EventCacheState, Data: agent.CacheState{ExpiresAt: now.Add(5 * time.Minute).UnixMilli()}}, "", now)
	later := now.Add(4 * time.Minute)
	m.observe(chunk("still working"), "", later)
	if _, cache := m.status(false, now.Add(6*time.Minute)); cache.Cold {
		t.Fatal("the cache is cold although the model streamed four minutes in")
	}
	if _, cache := m.status(true, now.Add(20*time.Minute)); cache.Cold {
		t.Fatal("the cache shows cold during a turn")
	}
	if _, cache := m.status(false, later.Add(5*time.Minute)); !cache.Cold {
		t.Fatal("the cache is not cold after five idle minutes")
	}
	m.observe(chunk("a new turn"), "", later.Add(10*time.Minute))
	if _, cache := m.status(false, later.Add(11*time.Minute)); cache.Cold {
		t.Fatal("new activity did not take the cold marker away")
	}
}

func TestAnAgentThatReportsOnlyAtTheEndOfATurnIsRecordedOnce(t *testing.T) {
	f := newFixture(t, nil)
	id := f.host.SessionID()
	f.host.observe(agent.Event{Type: agent.EventTurnStart, SessionID: id})
	f.host.observe(agent.Event{Type: agent.EventUsage, SessionID: id, Data: acp.UsageUpdate{Used: 0, Size: 1 << 20, Meta: &acp.UsageMeta{}}})
	f.host.observe(agent.Event{Type: agent.EventTurnEnd, SessionID: id, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 24986, CachedReadTokens: 69341, OutputTokens: 3800, ThoughtTokens: 1966}}})
	totals := f.host.Metrics().Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 94327 || totals.CacheReadTokens != 69341 || totals.CompletionTokens != 3800 || totals.ReasoningTokens != 1966 {
		t.Fatalf("totals = %+v, want one call with the turn's own numbers and no empty call for the usage update", totals)
	}
}

func TestATurnWhoseUsageUpdatesCarriedTokensIsNotCountedTwice(t *testing.T) {
	f := newFixture(t, nil)
	id := f.host.SessionID()
	f.host.observe(agent.Event{Type: agent.EventTurnStart, SessionID: id})
	f.host.observe(agent.Event{Type: agent.EventUsage, SessionID: id, Data: acp.UsageUpdate{Used: 100, Size: 200000, Meta: &acp.UsageMeta{PromptTokens: 100, CompletionTokens: 20}}})
	f.host.observe(agent.Event{Type: agent.EventTurnEnd, SessionID: id, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 100, OutputTokens: 20}}})
	if calls := f.host.Metrics().Snapshot().Totals.Calls; calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}
