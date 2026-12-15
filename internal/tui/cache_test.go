package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestFooterShowsTheCacheColdOnceItExpires(t *testing.T) {
	m, _, _ := newTestApp(t)
	now := time.Unix(1_000_000, 0)
	m.ui.now = func() time.Time { return now }
	expiry := now.Add(5 * time.Minute)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventCacheState, Data: agent.CacheState{ExpiresAt: expiry.UnixMilli()}}})
	if plain := stripped(m.View().Content); strings.Contains(plain, cacheColdLabel) {
		t.Fatalf("view = %q, want no cold marker while the cache is warm", plain)
	}
	now = expiry
	m = step(t, m, cacheExpiredMsg{})
	view := m.View().Content
	if !strings.Contains(stripped(view), cacheColdLabel) {
		t.Fatalf("view = %q, want the cold marker once the cache expired", stripped(view))
	}
	if !strings.Contains(view, m.st.Footer.Warning.Render(cacheColdLabel)) {
		t.Fatal("the cold marker should use the warning colour")
	}
	// A new turn writes a fresh entry, which clears the marker.
	m = step(t, m, eventMsg{ev: core.Event{Type: eventCacheState, Data: agent.CacheState{ExpiresAt: now.Add(5 * time.Minute).UnixMilli()}}})
	if plain := stripped(m.View().Content); strings.Contains(plain, cacheColdLabel) {
		t.Fatalf("view = %q, want the marker gone after a fresh cache write", plain)
	}
}

func TestCacheWakeIsScheduledOncePerExpiry(t *testing.T) {
	m, _, _ := newTestApp(t)
	now := time.Unix(1_000_000, 0)
	m.ui.now = func() time.Time { return now }
	if cmd := m.ui.cacheWakeCmd(); cmd != nil {
		t.Fatal("scheduled a wake-up without a reported cache")
	}
	m.ui.cacheExpiry = now.Add(time.Minute)
	if cmd := m.ui.cacheWakeCmd(); cmd == nil {
		t.Fatal("no wake-up for a cache that expires in a minute")
	}
	if cmd := m.ui.cacheWakeCmd(); cmd != nil {
		t.Fatal("scheduled the same expiry twice")
	}
	m.ui.cacheExpiry = now.Add(-time.Minute)
	if cmd := m.ui.cacheWakeCmd(); cmd != nil {
		t.Fatal("scheduled a wake-up for an expiry already past")
	}
}
