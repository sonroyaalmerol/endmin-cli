package worker

import (
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

const ReviewChangeLimit = 2

type ReviewLoop struct {
	mu      sync.Mutex
	changes map[string]int
}

func NewReviewLoop() *ReviewLoop {
	return &ReviewLoop{changes: map[string]int{}}
}

func (l *ReviewLoop) Record(runID string, outcome pipeline.Outcome) int {
	if l == nil || runID == "" || outcome != pipeline.OutcomeChanges {
		return l.Changes(runID)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changes == nil {
		l.changes = map[string]int{}
	}
	l.changes[runID]++
	return l.changes[runID]
}

func (l *ReviewLoop) Changes(runID string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changes[runID]
}

func (l *ReviewLoop) Exhausted(runID string) bool {
	return l.Changes(runID) > ReviewChangeLimit
}

func (l *ReviewLoop) Reset(runID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.changes, runID)
}
