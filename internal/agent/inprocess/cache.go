package inprocess

import (
	"context"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Provider prompt-cache warmth.
//
// A provider keeps a prompt cache entry for a fixed time after its last use.
// Once that time has passed, or the session has moved to another model, the
// next request misses and rewrites the whole prompt at the cache-write price.
// That makes it the one moment when trimming the history costs no cache hit.
// Trimming earlier would forfeit a cache that might still be read, so the
// session waits for the expiry: an idle session compacts the moment its cache
// goes cold, and a request that finds the cache cold compacts before it is
// sent, which covers an expiry in the middle of a long turn.
//
// The compaction is just enough: the oldest stale tool output is masked one
// result at a time until the prompt fits coldTarget, so a session already
// under it keeps its whole history.

// coldTargetTokens caps the prompt a cold cache is rewritten at. Cost grows
// with every token replayed on every later turn, not with the context window,
// so a large window does not raise it.
const coldTargetTokens = 64_000

// promptCache records when and on which model the provider cache was last
// used. It is guarded by the session mutex.
type promptCache struct {
	// active is set once a provider reports cache reads or writes, or from the
	// first request on a provider declared to cache without reporting it. A
	// provider that never caches has nothing to go cold, so its history is left
	// alone.
	active bool
	usedAt time.Time
	model  string
	// ttl is how long the entry outlives usedAt: the retention the request
	// asked for (llm.CacheTTL), raised to what the learner has seen it last.
	ttl time.Duration
	// generation is the compaction generation the entry was written at. A
	// request at a later one sent a changed prefix, so its miss says nothing
	// about the cache lifetime.
	generation int
	// timer fires the idle compaction when the entry expires.
	timer *time.Timer
}

func (s *session) retention(opts APIOptions, model string) string {
	if opts.CacheRetention != nil {
		if value := opts.CacheRetention(model); value != "" {
			return value
		}
	}
	if s.cacheRetention != "" {
		return s.cacheRetention
	}
	return spec.CacheRetentionShort
}

// cacheFloor is how long a model's cache is known to stay warm: the lifetime
// its provider is configured for, or else the one its retention implies.
func (s *session) cacheFloor(opts APIOptions, model string) time.Duration {
	if opts.CacheTTL != nil {
		if ttl := opts.CacheTTL(model); ttl > 0 {
			return ttl
		}
	}
	return llm.CacheTTL(s.retention(opts, model))
}

// assumeCache reports whether a model's provider caches without reporting it.
func (o APIOptions) assumeCache(model string) bool {
	return o.AssumeCache != nil && o.AssumeCache(model)
}

// now returns the session clock: the injected one in tests, the wall clock
// otherwise.
func (o APIOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// coldTarget is the prompt size, in tokens, a cold cache is compacted to.
func coldTarget(size int64) int64 {
	return min(size/2, coldTargetTokens)
}

// recordCacheUse notes a successful completion and returns when its cache
// entry expires, or the zero time while the provider has never reported a
// cache. sentAt is when the request was sent: the provider refreshes the entry
// when it reads the prompt, so the send time is the conservative start of the
// TTL. It also arms the idle compaction for that expiry.
//
// A request that follows an idle gap teaches learner how long the model's
// cache lives: a read proves the entry outlived the gap, and a miss on an
// unchanged prefix proves it did not. A provider that caches without reporting
// it shows neither, so it is not learned from.
func (s *session) recordCacheUse(ctx context.Context, sentAt time.Time, model, retention string, floor time.Duration, assumed bool, usage llm.Usage, size int64, now time.Time, learner *CacheLearner) time.Time {
	idleCtx := context.WithoutCancel(ctx)
	s.mu.Lock()
	wasActive := s.cache.active
	wasCold := wasActive && (s.cache.model != model || sentAt.Sub(s.cache.usedAt) >= s.cache.ttl)
	hit := usage.CacheReadTokens > 0
	if s.cache.active && !assumed && s.cache.model == model && !s.cache.usedAt.IsZero() && (hit || s.cache.generation == s.compactionGen) {
		// A failed save keeps the observation for this process; the next one
		// retries the write.
		if err := learner.Observe(model, retention, floor, sentAt.Sub(s.cache.usedAt), hit); err != nil && s.logger != nil {
			s.logger.Debug("apiagent: learned cache TTL not saved", "error", err)
		}
	}
	if assumed || hit || usage.CacheWriteTokens > 0 {
		s.cache.active = true
	}
	s.cache.usedAt = sentAt
	s.cache.model = model
	s.cache.generation = s.compactionGen
	s.cache.ttl = floor
	if !assumed {
		s.cache.ttl = learner.TTL(model, retention, floor)
	}
	if !s.cache.active {
		s.mu.Unlock()
		return time.Time{}
	}
	expiresAt := sentAt.Add(s.cache.ttl)
	if s.cache.timer != nil {
		s.cache.timer.Stop()
	}
	if !s.closed {
		s.cache.timer = s.afterFunc(max(expiresAt.Sub(now), 0), func() { s.compactWhenIdle(idleCtx, size) })
	}
	s.mu.Unlock()
	s.recordCacheTransition(ctx, model, wasActive, wasCold, usage)
	return expiresAt
}

// recordCacheTransition reports how this request changed the provider's prompt
// cache warmth, outside the session mutex.
func (s *session) recordCacheTransition(ctx context.Context, model string, wasActive, wasCold bool, usage llm.Usage) {
	wrote := usage.CacheWriteTokens > 0
	var kind string
	switch {
	case !wasActive && (usage.CacheReadTokens > 0 || wrote):
		kind = "cold_to_warm"
	case wasActive && usage.CacheReadTokens > 0:
		kind = "warm_hit"
	case wasActive && usage.CacheReadTokens == 0 && (wrote || wasCold):
		kind = "warm_to_cold"
	default:
		return
	}
	provider, id := metrics.SplitModelRef(model)
	s.recorder().RecordCacheTransition(s.scopeContext(ctx), metrics.CacheTransition{
		Provider:         provider,
		RequestModel:     id,
		Kind:             kind,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
	})
}

// stopColdTimer disarms the idle compaction, which a closing session does.
func (s *session) stopColdTimer() {
	s.mu.Lock()
	if s.cache.timer != nil {
		s.cache.timer.Stop()
		s.cache.timer = nil
	}
	s.mu.Unlock()
}

// cacheCold reports whether the next request to model will miss the provider
// cache: the entry has outlived its TTL or was written for another model.
func (s *session) cacheCold(now time.Time, model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cache.active || s.cache.usedAt.IsZero() {
		return false
	}
	return s.cache.model != model || now.Sub(s.cache.usedAt) >= s.cache.ttl
}

// compactWhenIdle is the expiry timer: an idle session compacts the moment its
// cache goes cold, so the next prompt is sent already trimmed. A running turn
// is left alone; its next request finds the cache cold and compacts then.
func (s *session) compactWhenIdle(ctx context.Context, size int64) {
	s.mu.Lock()
	if s.running || s.closed {
		s.mu.Unlock()
		return
	}
	result := s.maskColdLocked(size)
	s.mu.Unlock()
	s.announceColdCompaction(ctx, result)
}

// maskColdHistory compacts a history whose cache is cold and returns the
// history to send.
func (s *session) maskColdHistory(ctx context.Context, size int64) []llm.Message {
	s.mu.Lock()
	result := s.maskColdLocked(size)
	out := slices.Clone(s.history)
	s.mu.Unlock()
	s.announceColdCompaction(ctx, result)
	return out
}

// coldCompaction is what a cold-cache pass did to the history.
type coldCompaction struct {
	before   int64
	after    int64
	saved    int64
	messages int
	gen      int
}

// maskColdLocked masks the oldest tool output outside the recent window, one
// result at a time, until the prompt fits coldTarget. The caller holds the
// session mutex.
func (s *session) maskColdLocked(size int64) coldCompaction {
	framing := toolSchemaBytes(s.toolList) / bytesPerToken
	target := coldTarget(size)
	before := estimatePromptTokens(s.history)
	noop := coldCompaction{before: before, after: before, messages: len(s.history), gen: s.compactionGen}
	if s.calibratePromptTokens(before+framing) <= target {
		return noop
	}
	recent := recentTurnStart(s.history)
	history := slices.Clone(s.history)
	masked := false
	// The byte total is kept incrementally so the walk stays linear.
	budget := (s.calibratePromptBudget(target) - framing) * bytesPerToken
	total := estimatePromptBytes(history)
	for i := 0; i < recent && total > budget; i++ {
		message := history[i]
		if message.Role != "tool" || len(message.Images) == 0 && len(message.Content) <= compactMinToolBytes {
			continue
		}
		total -= int64(len(message.Images)*llm.ImagePromptBytes + len(message.Content) - len(compactedToolPlaceholder))
		message.Images = nil
		message.Content = compactedToolPlaceholder
		history[i] = message
		masked = true
	}
	if !masked {
		return noop
	}
	s.history = history
	s.compactionGen++
	after := estimatePromptTokens(s.history)
	s.lastPromptTokens = s.calibratePromptTokens(after + framing)
	s.lastEstimatedTokens = after + framing
	return coldCompaction{
		before:   before,
		after:    after,
		saved:    before - after,
		messages: len(s.history),
		gen:      s.compactionGen,
	}
}

// announceColdCompaction reports a cold-cache compaction, outside the lock.
// Masking can drop a memory reminder that rode on a tool result, so the client
// hears about it like any other compaction and re-injects memory.
func (s *session) announceColdCompaction(ctx context.Context, result coldCompaction) {
	if result.saved <= 0 {
		return
	}
	s.announceCompaction(ctx, "cold_cache", result.before, result.after, result.messages, result.messages)
	if err := s.emit(compactionUpdate{SessionUpdate: acp.UpdateCompaction, CompactionUpdate: acp.CompactionUpdate{Generation: uint64(result.gen)}}); err != nil && s.logger != nil {
		s.logger.Debug("apiagent: session update", "error", err)
	}
	if s.logger != nil {
		s.logger.Debug("apiagent: compacted stale tool output on a cold prompt cache", "session", s.id, "tokens", result.saved)
	}
}
