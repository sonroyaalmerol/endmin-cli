package daemon

import (
	"context"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/preview"
)

// hold counts a frontend attached to a run until the returned release.
func (s *Server) hold(runID string, viewer preview.Viewer) (release func()) {
	leave := s.opts.Viewers.Join(runID, viewer)
	s.attachMu.Lock()
	s.attached[runID]++
	s.attachMu.Unlock()
	return func() {
		leave()
		s.attachMu.Lock()
		defer s.attachMu.Unlock()
		if s.attached[runID]--; s.attached[runID] <= 0 {
			delete(s.attached, runID)
		}
	}
}

// watched says whether a frontend is attached to the run.
func (s *Server) watchedRun(runID string) bool {
	s.attachMu.Lock()
	defer s.attachMu.Unlock()
	return s.attached[runID] > 0
}

// reap closes the runs that sat idle, with no frontend attached, for the
// daemon.idle_close setting. They stay saved, to be restored on request.
func (s *Server) reap(ctx context.Context) {
	ticker := time.NewTicker(s.opts.ReapEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
		idle := s.idleClose()
		if idle <= 0 {
			continue
		}
		now := time.Now()
		for _, run := range s.opts.Core.Runs() {
			if s.watchedRun(run.ID()) || !idleFor(run, now, idle) {
				continue
			}
			closeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := run.Close(closeCtx); err != nil {
				s.log.Warn("daemon: close an idle run", "run", run.ID(), "error", err)
			} else {
				s.log.Info("daemon: closed an idle run; /resume starts it again", "run", run.ID())
			}
			cancel()
		}
	}
}

func (s *Server) idleClose() time.Duration {
	if s.opts.Settings == nil {
		return 0
	}
	idle, err := s.opts.Settings.Duration("daemon.idle_close")
	if err != nil {
		s.log.Warn("daemon: read daemon.idle_close", "error", err)
		return 0
	}
	return idle
}

// idleFor says the run did nothing for idle: no work in hand, or only a
// question nobody is there to answer.
func idleFor(run *core.Run, now time.Time, idle time.Duration) bool {
	activity := run.Activity()
	if activity.Busy && !activity.WaitingForUser {
		return false
	}
	return now.Sub(run.LastEvent()) >= idle
}
