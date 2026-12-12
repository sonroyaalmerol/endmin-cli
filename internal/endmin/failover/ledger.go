package failover

import (
	"sync"
	"time"
)

const (
	RateLimitCooldown = 60 * time.Second
	ProviderCooldown  = 30 * time.Second
)

type Ledger struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]entry
}

type entry struct {
	dead   bool
	until  time.Time
	reason string
}

func NewLedger(now func() time.Time) *Ledger {
	if now == nil {
		now = time.Now
	}
	return &Ledger{now: now, entries: make(map[string]entry)}
}

func (l *Ledger) Mark(model string, kind Kind, retryAfter time.Duration) {
	if l == nil || model == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]entry)
	}
	e := entry{reason: Label(kind)}
	switch kind {
	case NoKey, Auth, Rejected:
		e.dead = true
	case RateLimit, Quota:
		if retryAfter <= 0 {
			retryAfter = RateLimitCooldown
		}
		e.until = l.now().Add(retryAfter)
	case Provider:
		e.until = l.now().Add(ProviderCooldown)
	default:
		return
	}
	if prior, ok := l.entries[model]; ok && prior.dead {
		return
	}
	l.entries[model] = e
}

func (l *Ledger) Usable(model string) (bool, string) {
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

func (l *Ledger) Dead(model string) bool {
	ok, _ := l.Usable(model)
	return !ok
}
