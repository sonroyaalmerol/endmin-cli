package daemon

import (
	"context"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// join makes text that streamed in several patches one.
func join(patches []view.Patch) []view.Patch {
	var out []view.Patch
	for _, p := range patches {
		if n := len(out); p.Op == view.Grow && n > 0 && out[n-1].Op == view.Grow && out[n-1].ID == p.ID {
			out[n-1].Text += p.Text
			continue
		}
		out = append(out, p)
	}
	return out
}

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
			if s.opts.Screens.Watched(run.ID()) || !idleFor(run, now, idle) {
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
	return now.Sub(run.LastActive()) >= idle
}
