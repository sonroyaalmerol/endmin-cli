// Package standing decides when a session is told again where its run stands.
package standing

import "sync"

type Scope struct {
	RunID      string
	Stage      int
	Compaction uint64
}

type Reminder struct {
	mu   sync.Mutex
	owed bool
	told Scope
}

func (r *Reminder) Reset(owed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.owed, r.told = owed, Scope{}
}

func (r *Reminder) Claim(scope Scope, render func() string, fits func(string) bool) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var compacted uint64
	if r.told.RunID == scope.RunID && r.told.Stage == scope.Stage {
		compacted = r.told.Compaction
	}
	if !r.owed && scope.Compaction <= compacted {
		return ""
	}
	text := render()
	if text == "" || !fits(text) {
		return ""
	}
	scope.Compaction = max(scope.Compaction, compacted)
	r.owed, r.told = false, scope
	return text
}
