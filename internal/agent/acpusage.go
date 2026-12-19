package agent

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// EventCacheState reports when the provider's prompt cache for a session
// expires. It is its own event rather than part of EventUsage because a usage
// event also counts a workflow turn and feeds the fast breaker.
const EventCacheState EventType = "cache_state"

// CacheState is the data of EventCacheState. ExpiresAt is in Unix
// milliseconds; a request sent after it misses the cache and pays to write
// the whole prompt again.
type CacheState struct {
	ExpiresAt int64 `json:"expiresAt"`
}

// usageCacheState reads the cache expiry an agent put on a usage_update, as
// the in-process API agent does.
func usageCacheState(usage acp.UsageUpdate) (CacheState, bool) {
	if usage.Meta == nil || usage.Meta.CacheExpiresAt <= 0 {
		return CacheState{}, false
	}
	return CacheState{ExpiresAt: usage.Meta.CacheExpiresAt}, true
}

// turnCacheState derives the cache expiry from the usage an ACP agent returns
// with its prompt response, as agy does. Such an agent runs its own provider
// requests, so the host cannot see the cache directly: the response tells it
// whether the turn read or wrote the cache, and the end of the turn is close to
// the agent's last request, so the entry is taken to expire one short TTL after
// the turn ends. Gemini keeps its implicit cache for a best-effort time of up
// to 24 hours and evicts most entries sooner, and agy's backend sets its own
// TTL that it does not expose, so the short TTL is the conservative guess.
// It is not learned like an API model's: the usage sums every request of the
// turn, and the later ones read what the first wrote, so a read does not show
// that the cache outlived the idle gap. Once a turn has used the cache, every
// later turn reports an expiry.
func (s *Session) turnCacheState(result acp.PromptResult, endedAt time.Time) (CacheState, bool) {
	report := result.Usage
	if report == nil {
		return CacheState{}, false
	}
	s.mu.Lock()
	if report.CachedReadTokens > 0 || report.CachedWriteTokens > 0 {
		s.cacheSeen = true
	}
	seen := s.cacheSeen
	s.mu.Unlock()
	if !seen {
		return CacheState{}, false
	}
	return CacheState{ExpiresAt: endedAt.Add(llm.CacheTTL(spec.CacheRetentionShort)).UnixMilli()}, true
}
