package telemetry

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

type Turn struct {
	Started  time.Time
	FirstOut time.Time
	Metered  bool
}

func (t Turn) ttft() time.Duration {
	if t.FirstOut.IsZero() {
		return 0
	}
	return t.FirstOut.Sub(t.Started)
}

func AgentOutput(kind agent.EventType) bool {
	switch kind {
	case agent.EventMessageChunk, agent.EventThoughtChunk, agent.EventToolCall:
		return true
	}
	return false
}

func TurnRecord(provider, id string, usage acp.PromptUsage, turn Turn) (metrics.CallRecord, bool) {
	if usage.InputTokens+usage.OutputTokens+usage.CachedReadTokens == 0 {
		return metrics.CallRecord{}, false
	}
	return metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.InputTokens + usage.CachedReadTokens,
		CompletionTokens: usage.OutputTokens,
		ReasoningTokens:  usage.ThoughtTokens,
		CacheReadTokens:  usage.CachedReadTokens,
		CacheWriteTokens: usage.CachedWriteTokens,
		Duration:         time.Since(turn.Started),
		TTFT:             turn.ttft(),
	}, true
}

func UsageRecord(provider, id string, usage acp.UsageUpdate) metrics.CallRecord {
	return metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.Meta.PromptTokens,
		CompletionTokens: usage.Meta.CompletionTokens,
		ReasoningTokens:  usage.Meta.ReasoningTokens,
		CacheReadTokens:  usage.Meta.CacheReadTokens,
		CacheWriteTokens: usage.Meta.CacheWriteTokens,
		ContextWindow:    int(usage.Size),
	}
}
