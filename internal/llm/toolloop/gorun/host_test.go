package gorun

import (
	"testing"
	"time"
)

type steppedClock struct {
	now  time.Time
	left time.Duration
}

func (c *steppedClock) Now() time.Time { return c.now }

func (c *steppedClock) AfterFunc(d time.Duration, _ func()) Timer {
	c.left = d
	return c
}

func (c *steppedClock) Stop() bool { return true }

func (c *steppedClock) Reset(d time.Duration) bool {
	c.left = d
	return false
}

func TestOnlyTimeOutsideHostCallsUsesUpTheScriptTimeout(t *testing.T) {
	clock := &steppedClock{}
	limit := startBudget(clock, 10*time.Second, func() {})
	clock.now = clock.now.Add(3 * time.Second)
	limit.pause()
	clock.now = clock.now.Add(time.Hour)
	limit.resume()
	clock.now = clock.now.Add(2 * time.Second)
	limit.pause()
	limit.resume()
	if clock.left != 5*time.Second {
		t.Fatalf("time left = %v, want 5s: 5 of the 10 seconds were spent outside host calls", clock.left)
	}
}
