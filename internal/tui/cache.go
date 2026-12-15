package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

// The provider's prompt cache goes cold while the session sits idle, when no
// event arrives to say so. The agent reports when the cache entry expires, so
// the footer schedules one wake-up for that moment and shows the cache as cold
// from then on: the next prompt will likely pay to write the whole context
// again.

// cacheColdLabel is the footer marker for an expired prompt cache. Most
// providers keep the cache for a best-effort time, so the expiry is an
// estimate: the entry can be evicted sooner or outlive it.
const cacheColdLabel = "cache likely cold"

// cacheExpiredMsg wakes the UI when the prompt cache expires so the footer
// redraws without waiting for the next event.
type cacheExpiredMsg struct{}

// cacheStateData mirrors agent.CacheState: when the prompt cache expires, in
// Unix milliseconds.
type cacheStateData struct {
	ExpiresAt int64 `json:"expiresAt"`
}

// cacheWakeCmd schedules the redraw for a cache expiry not scheduled yet. An
// expiry already past needs no wake-up: the next frame shows it.
func (a *ui) cacheWakeCmd() tea.Cmd {
	expiry := a.cacheExpiry
	if expiry.IsZero() || expiry.Equal(a.cacheWake) {
		return nil
	}
	wait := expiry.Sub(a.currentTime())
	if wait <= 0 {
		return nil
	}
	a.cacheWake = expiry
	return tea.Tick(wait, func(time.Time) tea.Msg {
		return cacheExpiredMsg{}
	})
}

// cacheCold reports whether the footer's prompt cache has expired.
func (f footerState) cacheCold() bool {
	return !f.cache.IsZero() && !f.now.Before(f.cache)
}

// expiry converts the reported expiry to a time.
func (d cacheStateData) expiry() time.Time {
	return time.UnixMilli(d.ExpiresAt)
}
