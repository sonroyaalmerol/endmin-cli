package core

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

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

func TestAntigravityWorkerCountsTurnAfterContextUpdates(t *testing.T) {
	h := newFixture(t, nil).host
	const model = "antigravity/worker"
	for _, used := range []int64{8300, 12450, 15600} {
		update := acp.UsageUpdate{Used: used, Size: 1 << 20, Meta: &acp.UsageMeta{}}
		if h.recordWorkerUsage(t.Context(), model, update) {
			t.Fatalf("context update with %d tokens was counted as a call", used)
		}
	}
	end := agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 8354, CachedReadTokens: 802658, OutputTokens: 1646}}
	h.recordWorkerTurn(t.Context(), model, end, turnUsage{})
	totals := h.Metrics().Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 811012 || totals.CacheReadTokens != 802658 || totals.CompletionTokens != 1646 {
		t.Fatalf("turn totals = %+v, want one call with 812658 tokens including 802658 cached", totals)
	}
}
