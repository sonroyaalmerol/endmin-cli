package webui

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/cborx"
)

// adopt shows run on the pages as it went from its start. Whichever frontend
// started a run, the pages keep one record of it.
func (s *Server) adopt(run *core.Run, task core.Task, started time.Time) *record {
	s.adoptMu.Lock()
	defer s.adoptMu.Unlock()
	if rec, ok := s.store.get(run.ID()); ok {
		return rec
	}
	history, sub := run.Attach()
	stop := make(chan struct{})
	s.wg.Go(func() {
		defer sub.Unsubscribe()
		select {
		case <-s.done:
			close(stop)
		case <-stop:
		}
	})
	rec := newRecord(base.Replay(&s.wg, history, sub.Events(), stop), run, run.ID(), task, started)
	s.store.add(rec)
	return rec
}

// adoptRuns adopts every run of the Core, those started from elsewhere, such
// as the terminal, included.
func (s *Server) adoptRuns() {
	watch := s.core.WatchRuns()
	defer watch.Unsubscribe()
	for _, run := range s.core.Runs() {
		s.adoptRun(run)
	}
	for {
		select {
		case notice, ok := <-watch.Events():
			if !ok {
				return
			}
			if notice.Type != core.RunStarted {
				continue
			}
			if run, err := s.core.Run(notice.RunID); err == nil {
				s.adoptRun(run)
			}
		case <-s.done:
			return
		}
	}
}

func (s *Server) adoptRun(run *core.Run) {
	info := run.Info()
	s.adopt(run, core.Task{Text: info.Text, Cwd: info.Cwd, AddDirs: info.AddDirs}, info.Started)
}

// plainData is an event's data as values the pages encode as they like:
// the data of a run restored from disk is still CBOR.
func plainData(data any) any {
	raw, ok := data.(cborx.Raw)
	if !ok {
		return data
	}
	var value any
	if err := cborx.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return value
}
