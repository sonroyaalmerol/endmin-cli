package agent

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

func TestTurnCacheStateFollowsTheReportedCache(t *testing.T) {
	s := &Session{}
	ended := time.Unix(1_000_000, 0)
	if _, ok := s.turnCacheState(acp.PromptResult{}, ended); ok {
		t.Fatal("a turn without usage reported a cache state")
	}
	if _, ok := s.turnCacheState(acp.PromptResult{Usage: &acp.PromptUsage{InputTokens: 900}}, ended); ok {
		t.Fatal("a turn that never touched the cache reported a cache state")
	}
	state, ok := s.turnCacheState(acp.PromptResult{Usage: &acp.PromptUsage{InputTokens: 900, CachedReadTokens: 800}}, ended)
	if !ok || state.ExpiresAt != ended.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("state = %+v, %v; want an expiry one short TTL after the turn", state, ok)
	}
	// Once the agent has used the cache, a later turn that happens to miss it
	// still wrote a fresh entry, so it reports an expiry too.
	later := ended.Add(time.Hour)
	state, ok = s.turnCacheState(acp.PromptResult{Usage: &acp.PromptUsage{InputTokens: 900}}, later)
	if !ok || state.ExpiresAt != later.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("state = %+v, %v; want the later turn to report its expiry", state, ok)
	}
}

func TestUsageCacheStateReadsTheMeta(t *testing.T) {
	if _, ok := usageCacheState(acp.UsageUpdate{Used: 10}); ok {
		t.Fatal("a usage update without meta reported a cache state")
	}
	state, ok := usageCacheState(acp.UsageUpdate{Meta: &acp.UsageMeta{CacheExpiresAt: 42}})
	if !ok || state.ExpiresAt != 42 {
		t.Fatalf("state = %+v, %v; want the meta expiry", state, ok)
	}
}

func TestParseUsageCarriesReasoningTokens(t *testing.T) {
	usage, ok := parseUsage(json.RawMessage(`{"prompt_tokens":11,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":7}}`), nil, nil)
	if !ok {
		t.Fatal("parseUsage rejected a valid usage payload")
	}
	if usage.Meta == nil || usage.Meta.ReasoningTokens != 7 {
		t.Fatalf("meta = %+v, want ReasoningTokens 7", usage.Meta)
	}
}
