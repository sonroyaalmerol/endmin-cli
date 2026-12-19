package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// join compacts the private slice returned by Since. Size each run once
// so catching up on a slow link copies each fragment only once.
func join(patches []view.Patch) []view.Patch {
	out := patches[:0]
	for i := 0; i < len(patches); {
		p := patches[i]
		end := i + 1
		if p.Op == view.Grow {
			size := len(p.Text)
			for end < len(patches) && patches[end].Op == view.Grow && patches[end].ID == p.ID {
				size += len(patches[end].Text)
				end++
			}
			if end > i+1 {
				var text strings.Builder
				text.Grow(size)
				for j := i; j < end; j++ {
					if _, err := text.WriteString(patches[j].Text); err != nil {
						panic(err)
					}
				}
				p.Text = text.String()
			}
		}
		out = append(out, p)
		i = end
	}
	clear(patches[len(out):])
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
