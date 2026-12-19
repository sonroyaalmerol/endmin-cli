// Package clock schedules redraws when displayed times change.
package clock

import (
	"fmt"
	"time"
)

// Frame is the time as one paint shows it. What reads differently as time
// goes on, a countdown or an age, says when it next changes, and the screen
// is painted again then: it moves by itself, not when the data behind it is
// next fetched.
type Frame struct {
	Now time.Time
	// Last is when the screen was painted before.
	Last time.Time
	// Next is the earliest such change; zero when nothing moves.
	Next time.Time
	// Lapsed is set when a time shown went by since the last paint, as a
	// limit that reset: what was fetched before it no longer holds.
	Lapsed bool
}

// At notes that the screen reads differently at t.
func (c *Frame) At(t time.Time) {
	if t.After(c.Now) && (c.Next.IsZero() || t.Before(c.Next)) {
		c.Next = t
	}
}

// Until says how long until t, as people say it, and goes down as t nears.
func (c *Frame) Until(t time.Time) string {
	left := t.Sub(c.Now)
	text, step := wait(left)
	shown := left.Truncate(step)
	next := t.Add(-shown)
	if !next.After(c.Now) {
		switch left {
		case time.Hour:
			step = time.Second
		case 24 * time.Hour:
			step = time.Minute
		}
		next = next.Add(step)
	}
	c.At(next)
	return text
}

// Ago says how long since t, and goes up.
func (c *Frame) Ago(t time.Time) string {
	gone := c.Now.Sub(t)
	if gone < time.Minute {
		c.At(t.Add(time.Minute))
		return "just now"
	}
	text, step := wait(gone)
	c.At(t.Add(gone.Truncate(step) + step))
	return text + " ago"
}

// Passed says whether t went by, and notes the moment it will. One that went
// by since the last paint lapses what was fetched.
func (c *Frame) Passed(t time.Time) bool {
	if t.After(c.Now) {
		c.At(t)
		return false
	}
	if t.After(c.Last) {
		c.Lapsed = true
	}
	return true
}

// wait reads a duration the way people say it, finer as it gets shorter: 3
// days 4h, 2h 13m, 12m 05s, 42s. step is how much it must change to read
// differently.
func wait(d time.Duration) (text string, step time.Duration) {
	d = max(d, 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds())), time.Second
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60), time.Second
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60), time.Minute
	}
	days := int(d.Hours()) / 24
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	if hours := int(d.Hours()) % 24; hours > 0 {
		return fmt.Sprintf("%d %s %dh", days, unit, hours), time.Hour
	}
	return fmt.Sprintf("%d %s", days, unit), time.Hour
}
