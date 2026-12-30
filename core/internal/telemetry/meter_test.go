package telemetry

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

func chunk(text string) agent.Event {
	return agent.Event{Type: agent.EventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: text}}}
}

func TestUsageIsEstimatedWhileTheAgentSaysNothingAndRealOnceItDoes(t *testing.T) {
	var m Meter
	now := time.Unix(1_000_000, 0)
	m.Observe(agent.Event{Type: agent.EventUsage, Data: acp.UsageUpdate{Used: 1000, Size: 100_000, Meta: &acp.UsageMeta{PromptTokens: 1000, CompletionTokens: 10}}}, "", now)
	m.Observe(chunk(string(make([]byte, 400))), "", now)
	usage, _ := m.Status(true, now)
	if !usage.Estimated || usage.Context != 1100 || usage.Output != 110 {
		t.Fatalf("while streaming the usage is %+v, want an estimate of 100 tokens more", usage)
	}
	m.Observe(agent.Event{Type: agent.EventUsage, Data: acp.UsageUpdate{Used: 1200, Meta: &acp.UsageMeta{PromptTokens: 1200, CompletionTokens: 90}}}, "", now)
	if usage, _ := m.Status(true, now); usage.Estimated || usage.Context != 1200 || usage.Input != 2200 || usage.Output != 100 {
		t.Fatalf("after a real report the usage is %+v", usage)
	}
	// A turn that reported its own usage is not counted again at its end.
	m.Observe(agent.Event{Type: agent.EventTurnEnd, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 5000, OutputTokens: 500}}}, "", now)
	if usage, _ := m.Status(false, now); usage.Input != 2200 {
		t.Fatalf("the turn was counted twice: %+v", usage)
	}
}

func TestAnAgentThatReportsAtTheEndOfATurnGetsItsRealNumbersThen(t *testing.T) {
	var m Meter
	now := time.Unix(1_000_000, 0)
	m.Observe(agent.Event{Type: agent.EventTurnStart}, "", now)
	m.Observe(chunk("some text the model streams"), "", now)
	m.Observe(agent.Event{Type: agent.EventTurnEnd, Data: agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 5000, OutputTokens: 400, ThoughtTokens: 100}}}, "", now)
	if usage, _ := m.Status(false, now); usage.Estimated || usage.Input != 5000 || usage.Output != 500 {
		t.Fatalf("usage = %+v, want agy's own numbers for the turn", usage)
	}
}

func TestTheCacheGoesColdOnlyWhileIdleAndActivityKeepsItWarm(t *testing.T) {
	var m Meter
	now := time.Unix(1_000_000, 0)
	m.Observe(agent.Event{Type: agent.EventCacheState, Data: agent.CacheState{ExpiresAt: now.Add(5 * time.Minute).UnixMilli()}}, "", now)
	later := now.Add(4 * time.Minute)
	m.Observe(chunk("still working"), "", later)
	if _, cache := m.Status(false, now.Add(6*time.Minute)); cache.Cold {
		t.Fatal("the cache is cold although the model streamed four minutes in")
	}
	if _, cache := m.Status(true, now.Add(20*time.Minute)); cache.Cold {
		t.Fatal("the cache shows cold during a turn")
	}
	if _, cache := m.Status(false, later.Add(5*time.Minute)); !cache.Cold {
		t.Fatal("the cache is not cold after five idle minutes")
	}
	m.Observe(chunk("a new turn"), "", later.Add(10*time.Minute))
	if _, cache := m.Status(false, later.Add(11*time.Minute)); cache.Cold {
		t.Fatal("new activity did not take the cold marker away")
	}
}

func TestAWindowTheAgentReportedHoldsForItsModelOnly(t *testing.T) {
	var m Meter
	now := time.Now()
	m.Observe(agent.Event{Type: agent.EventUsage, Data: acp.UsageUpdate{Used: 10, Size: 64_000}}, "acp/x", now)
	must.Equal(t, m.ReportedWindow("acp/x"), 64_000)
	if got := m.ReportedWindow("acp/y"); got != 0 {
		t.Fatalf("window of acp/y = %d, want none: it reported nothing", got)
	}
}
