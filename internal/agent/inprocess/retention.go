package inprocess

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// Learned prompt-cache lifetimes.
//
// Most providers keep a cache entry for a best-effort time they do not
// publish: Gemini's implicit cache lasts "up to 24 hours" but is evicted
// earlier under load, and Ollama Cloud documents no lifetime at all. The
// configured retention only gives the floor a provider is expected to honour.
// The learner raises a model's TTL above that floor from what its requests
// show: a request sent after an idle gap that still read the cache proves the
// entry lived at least that long, and one that found it gone, with the prompt
// prefix unchanged, caps it. A window of recent gaps lets the estimate fall
// again when a provider starts evicting sooner.

// cacheGapWindow is how many recent idle gaps a model keeps.
const cacheGapWindow = 16

// maxLearnedCacheTTL caps a learned TTL at the longest lifetime any provider
// documents for an implicit cache.
const maxLearnedCacheTTL = 24 * time.Hour

// cacheLearnFile is the file, in the agent directory, the learned gaps are
// kept in across runs.
const cacheLearnFile = "prompt-cache-ttl.json"

// CacheGap is one idle gap a model's cache was seen to survive or not.
type CacheGap struct {
	GapMillis int64 `json:"gapMs"`
	Hit       bool  `json:"hit"`
}

// CacheLearner estimates each model's prompt-cache TTL from the idle gaps it
// has seen hit or miss. It is safe for concurrent use.
type CacheLearner struct {
	mu     sync.Mutex
	path   string
	loaded bool
	models map[string][]CacheGap
}

// cacheLearners shares one learner per file, so every session of a process
// learns from the others.
var cacheLearners sync.Map

// CacheLearnerFor returns the learner kept in agentDir. An empty agentDir
// gives one that learns in memory only.
func CacheLearnerFor(agentDir string) *CacheLearner {
	if agentDir == "" {
		return &CacheLearner{loaded: true}
	}
	path := filepath.Join(agentDir, cacheLearnFile)
	learner, _ := cacheLearners.LoadOrStore(path, &CacheLearner{path: path})
	return learner.(*CacheLearner)
}

// TTL is the cache lifetime to expect for model: the longest gap that hit
// with no miss at or below it, but never under floor, the configured TTL.
func (l *CacheLearner) TTL(model string, floor time.Duration) time.Duration {
	if l == nil {
		return floor
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadLocked()
	gaps := l.models[model]
	shortestMiss := time.Duration(-1)
	for _, gap := range gaps {
		if span := time.Duration(gap.GapMillis) * time.Millisecond; !gap.Hit && (shortestMiss < 0 || span < shortestMiss) {
			shortestMiss = span
		}
	}
	ttl := floor
	for _, gap := range gaps {
		span := time.Duration(gap.GapMillis) * time.Millisecond
		if gap.Hit && span > ttl && (shortestMiss < 0 || span < shortestMiss) {
			ttl = span
		}
	}
	return min(ttl, max(floor, maxLearnedCacheTTL))
}

// Observe records that a request sent gap after the previous one to model hit
// the cache or not. A gap under floor is not recorded: the provider is
// expected to keep the entry that long, so it shows nothing new. The error is
// a failed save: the observation still counts for this process.
func (l *CacheLearner) Observe(model string, floor, gap time.Duration, hit bool) error {
	if l == nil || model == "" || gap < floor {
		return nil
	}
	l.mu.Lock()
	l.loadLocked()
	if l.models == nil {
		l.models = map[string][]CacheGap{}
	}
	gaps := append(l.models[model], CacheGap{GapMillis: gap.Milliseconds(), Hit: hit})
	if len(gaps) > cacheGapWindow {
		gaps = slices.Clone(gaps[len(gaps)-cacheGapWindow:])
	}
	l.models[model] = gaps
	data, err := json.Marshal(cacheLearnState{Models: l.models})
	path := l.path
	l.mu.Unlock()
	if err != nil {
		return fmt.Errorf("agent: encode learned cache gaps: %w", err)
	}
	if path == "" {
		return nil
	}
	if err := fileio.WriteAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("agent: save learned cache gaps: %w", err)
	}
	return nil
}

// cacheLearnState is the file format of the learned gaps.
type cacheLearnState struct {
	Models map[string][]CacheGap `json:"models"`
}

// loadLocked reads the learned gaps on first use. A missing or unreadable
// file starts the learner empty. The caller holds the mutex.
func (l *CacheLearner) loadLocked() {
	if l.loaded {
		return
	}
	l.loaded = true
	data, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	var state cacheLearnState
	if json.Unmarshal(data, &state) == nil && state.Models != nil {
		l.models = state.Models
	}
}
