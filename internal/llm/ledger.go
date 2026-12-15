package llm

import (
	"sync"
	"time"
)

const (
	FailoverRateLimitCooldown = 60 * time.Second
	FailoverProviderCooldown  = 30 * time.Second
)

type FailoverLedger struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]entry
}

type entry struct {
	dead   bool
	until  time.Time
	reason string
}

func NewFailoverLedger(now func() time.Time) *FailoverLedger {
	if now == nil {
		now = time.Now
	}
	return &FailoverLedger{now: now, entries: make(map[string]entry)}
}

func (l *FailoverLedger) Mark(model string, kind FailoverKind, retryAfter time.Duration) {
	if l == nil || model == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]entry)
	}
	e := entry{reason: FailoverLabel(kind)}
	switch kind {
	case FailoverNoKey, FailoverAuth, FailoverRejected:
		e.dead = true
	case FailoverRateLimit, FailoverQuota:
		if retryAfter <= 0 {
			retryAfter = FailoverRateLimitCooldown
		}
		e.until = l.now().Add(retryAfter)
	case FailoverProvider:
		e.until = l.now().Add(FailoverProviderCooldown)
	default:
		return
	}
	if prior, ok := l.entries[model]; ok && prior.dead {
		return
	}
	l.entries[model] = e
}

func (l *FailoverLedger) Usable(model string) (bool, string) {
	if l == nil {
		return true, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[model]
	if !ok {
		return true, ""
	}
	if e.dead {
		return false, e.reason
	}
	if !e.until.IsZero() && l.now().Before(e.until) {
		return false, e.reason
	}
	return true, ""
}

func (l *FailoverLedger) Dead(model string) bool {
	ok, _ := l.Usable(model)
	return !ok
}
