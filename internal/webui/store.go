package webui

import (
	"log/slog"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

const defaultMaxRuns = 200

type store struct {
	mu    sync.Mutex
	runs  map[string]*record
	order []string
	max   int
	wg    sync.WaitGroup
}

func newStore(max int) *store {
	if max <= 0 {
		max = defaultMaxRuns
	}
	return &store{runs: map[string]*record{}, max: max}
}

func (s *store) add(rec *record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.runs[rec.runID]; !exists {
		s.order = append(s.order, rec.runID)
	}
	s.runs[rec.runID] = rec
	s.evictLocked()
	s.wg.Go(func() {
		defer errs.Recover(func(err error) {
			slog.Default().Error("record consumer panic", "run", rec.runID, "error", err)
		})
		rec.consume()
	})
}

func (s *store) get(id string) (*record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.runs[id]
	return rec, ok
}

func (s *store) list() []*record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*record, 0, len(s.order))
	for _, v := range slices.Backward(s.order) {
		if rec := s.runs[v]; rec != nil {
			out = append(out, rec)
		}
	}
	return out
}

func (s *store) close() {
	s.wg.Wait()
}

func (s *store) evictLocked() {
	for len(s.order) > s.max {
		index := -1
		for i, id := range s.order {
			if rec := s.runs[id]; rec != nil && rec.isEnded() {
				index = i
				break
			}
		}
		if index < 0 {
			return
		}
		id := s.order[index]
		s.order = append(s.order[:index], s.order[index+1:]...)
		delete(s.runs, id)
	}
}
