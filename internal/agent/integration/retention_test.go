package integration_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	learnModel = "openai/gpt-5"
	floorTTL   = 5 * time.Minute
)

func TestCacheLearnerStartsAtTheFloor(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != floorTTL {
		t.Fatalf("TTL = %s, want the floor %s", got, floorTTL)
	}
	var none *agent.CacheLearner
	if got := none.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != floorTTL {
		t.Fatalf("nil learner TTL = %s, want the floor", got)
	}
}

func TestCacheLearnerRaisesTheTTLToTheLongestHit(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 12*time.Minute, true)
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 20*time.Minute, true)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 20*time.Minute {
		t.Fatalf("TTL = %s, want the longest hit 20m", got)
	}
	if got := learner.TTL("zai/glm-5", spec.CacheRetentionShort, floorTTL); got != floorTTL {
		t.Fatalf("another model's TTL = %s, want the floor", got)
	}
}

func TestCacheLearnerCapsTheTTLBelowAMiss(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 12*time.Minute, true)
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 30*time.Minute, true)
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 20*time.Minute, false)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 12*time.Minute {
		t.Fatalf("TTL = %s, want 12m: the 30m hit is above the 20m miss", got)
	}
}

func TestCacheLearnerForgetsAMissOutsideItsWindow(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 6*time.Minute, false)
	for range 16 {
		learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 15*time.Minute, true)
	}
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 15*time.Minute {
		t.Fatalf("TTL = %s, want 15m once the old miss left the window", got)
	}
}

func TestCacheLearnerIgnoresGapsUnderTheFloor(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 30*time.Minute, true)
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, time.Minute, false)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 30*time.Minute {
		t.Fatalf("TTL = %s, want 30m: a miss under the floor is not recorded", got)
	}
}

func TestCacheLearnerCapsAtADay(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 30*time.Hour, true)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 24*time.Hour {
		t.Fatalf("TTL = %s, want the 24h cap", got)
	}
}

func TestCacheLearnerKeepsLongAndShortRetentionsApart(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionLong, time.Hour, 2*time.Hour, true)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != floorTTL {
		t.Fatalf("short TTL = %s, want %s after a long-retention hit", got, floorTTL)
	}
	if got := learner.TTL(learnModel, spec.CacheRetentionLong, time.Hour); got != 2*time.Hour {
		t.Fatalf("long TTL = %s, want 2h after a 2h hit", got)
	}
}

func TestCacheLearnerPersistsAcrossRuns(t *testing.T) {
	dir := t.TempDir()
	agent.CacheLearnerFor(dir).Observe(learnModel, spec.CacheRetentionShort, floorTTL, 18*time.Minute, true)
	data, err := os.ReadFile(filepath.Join(dir, "prompt-cache-ttl.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A new process finds the file in a fresh agent directory.
	next := t.TempDir()
	if err := os.WriteFile(filepath.Join(next, "prompt-cache-ttl.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agent.CacheLearnerFor(next).TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 18*time.Minute {
		t.Fatalf("TTL after reload = %s, want 18m", got)
	}
}

func TestLearnedCacheTTLKeepsALongerIdleWarm(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 20*time.Minute, true)
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, learner: learner})
	clock.advance(10 * time.Minute)
	promptNext(t, session)
	if masked := countMasked(maskedResults(comp)); masked != 0 {
		t.Fatalf("%d results masked after 10m idle, want none under a learned 20m TTL", masked)
	}
}

func TestAnIdleGapThatStillHitsIsLearned(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	_, session, clock, _ := coldCacheSession(t, cacheSetup{usage: cachedUsage, window: tightWindow, learner: learner})
	clock.advance(20 * time.Minute)
	promptNext(t, session)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 20*time.Minute {
		t.Fatalf("TTL = %s, want 20m after a request 20m idle still read the cache", got)
	}
}

func TestAMissOnAnUnchangedPrefixIsLearned(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 30*time.Minute, true)
	missAfterFirst := func(n int) string {
		if n <= toolTurns+1 {
			return cachedUsage
		}
		return uncachedUsage
	}
	// No window: the history is under every target, so nothing is masked.
	_, session, clock, _ := coldCacheSession(t, cacheSetup{usageFor: missAfterFirst, learner: learner})
	clock.advance(20 * time.Minute)
	promptNext(t, session)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != floorTTL {
		t.Fatalf("TTL = %s, want the floor after a 20m miss below the 30m hit", got)
	}
}

func TestAMissAfterOurOwnCompactionIsNotLearned(t *testing.T) {
	learner := agent.CacheLearnerFor("")
	missAfterFirst := func(n int) string {
		if n <= toolTurns+1 {
			return cachedUsage
		}
		return uncachedUsage
	}
	comp, session, clock, _ := coldCacheSession(t, cacheSetup{usageFor: missAfterFirst, window: tightWindow, learner: learner})
	clock.advance(20 * time.Minute)
	promptNext(t, session)
	if countMasked(maskedResults(comp)) == 0 {
		t.Fatal("the cold cache was not compacted, so the test proves nothing")
	}
	// Had the 20m miss been recorded, it would cap this 30m hit.
	learner.Observe(learnModel, spec.CacheRetentionShort, floorTTL, 30*time.Minute, true)
	if got := learner.TTL(learnModel, spec.CacheRetentionShort, floorTTL); got != 30*time.Minute {
		t.Fatalf("TTL = %s, want 30m: a miss on a prefix we rewrote says nothing", got)
	}
}
