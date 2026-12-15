package tui

import "time"

var SpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const frameDelay = 80 * time.Millisecond

type Spinner struct {
	now time.Time
}

func SpinnerFrame(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	idx := int(now.UnixMilli()/frameDelay.Milliseconds()) % len(SpinnerFrames)
	if idx < 0 {
		idx += len(SpinnerFrames)
	}
	return SpinnerFrames[idx]
}

func (s *Spinner) Advance(now time.Time) {
	s.now = now
}

func (s *Spinner) Render() string {
	return SpinnerFrame(s.now)
}
