package agent

import (
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// Provider prompt-cache warmth.
//
// A provider keeps a prompt cache entry for a fixed time after its last use.
// Once that time has passed, or the session has moved to another model, the
// next request misses and rewrites the whole prompt at the cache-write price.
// That makes it the one moment when trimming the history costs no cache hit,
// so stale tool output outside the recent window is masked then instead of
// waiting for the context watermark.

const (
	// promptCacheTTL is the lifetime of a cache entry under the short retention
	// the session requests: Anthropic's 5-minute TTL, and the lower bound of
	// OpenAI's in-memory retention. Guessing cold on a cache that is still warm
	// only costs one rewrite of the tail, so the shorter bound is the safe one.
	promptCacheTTL = 5 * time.Minute
	// coldMaskMinTokens is the smallest saving worth masking on a cold cache.
	// Below it the model loses tool output for a negligible prompt reduction.
	coldMaskMinTokens = 1024
)

// promptCache records when and on which model the provider cache was last
// used. It is guarded by the session mutex.
type promptCache struct {
	// active is set once a provider reports cache reads or writes. A provider
	// that never caches has nothing to go cold, so its history is left alone.
	active bool
	usedAt time.Time
	model  string
}

// now returns the session clock: the injected one in tests, the wall clock
// otherwise.
func (o APIOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// recordCacheUse notes a successful completion. sentAt is when the request was
// sent: the provider refreshes the entry when it reads the prompt, so the send
// time is the conservative start of the TTL.
func (s *session) recordCacheUse(sentAt time.Time, model string, usage llm.Usage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if usage.CacheReadTokens > 0 || usage.CacheWriteTokens > 0 {
		s.cache.active = true
	}
	s.cache.usedAt = sentAt
	s.cache.model = model
}

// cacheCold reports whether the next request to model will miss the provider
// cache: the entry has outlived its TTL or was written for another model.
func (s *session) cacheCold(now time.Time, model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cache.active || s.cache.usedAt.IsZero() {
		return false
	}
	return s.cache.model != model || now.Sub(s.cache.usedAt) >= promptCacheTTL
}

// maskColdHistory masks the tool output outside the recent window once the
// cache is cold. It returns the history to send and whether it changed. A
// saving below coldMaskMinTokens leaves the history as it is.
func (s *session) maskColdHistory() ([]llm.Message, bool) {
	s.mu.Lock()
	masked := compactToolOutput(s.history, recentTurnStart(s.history))
	saved := estimatePromptTokens(s.history) - estimatePromptTokens(masked)
	if saved < coldMaskMinTokens {
		out := slices.Clone(s.history)
		s.mu.Unlock()
		return out, false
	}
	s.history = masked
	s.compactionGen++
	generation := s.compactionGen
	s.lastPromptTokens = max(s.lastPromptTokens-saved, 0)
	out := slices.Clone(s.history)
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Debug("apiagent: masked stale tool output on a cold prompt cache", "session", s.id, "tokens", saved, "generation", generation)
	}
	return out, true
}
