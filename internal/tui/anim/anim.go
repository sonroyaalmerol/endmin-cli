package anim

import "time"

var Frames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const frameDelay = 80 * time.Millisecond

type Spinner struct {
	now time.Time
}

func Frame(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/frameDelay.Milliseconds()) % len(Frames)
	if idx < 0 {
		idx += len(Frames)
	}
	return Frames[idx]
}

func (s *Spinner) Advance(now time.Time) {
	s.now = now
}

func (s *Spinner) Render() string {
	return Frame(s.now)
}
