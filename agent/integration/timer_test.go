package integration_test

import "time"

// captureColdTimers replaces the cold-cache timer with one that records its
// callback instead of waiting for the TTL, and returns the recorded callbacks
// and the scheduler.
func captureColdTimers() (fire func() int, schedule func(time.Duration, func()) *time.Timer) {
	var pending []func()
	schedule = func(_ time.Duration, f func()) *time.Timer {
		pending = append(pending, f)
		return time.NewTimer(time.Hour)
	}
	fire = func() int {
		fired := len(pending)
		if fired > 0 {
			pending[fired-1]()
		}
		pending = nil
		return fired
	}
	return fire, schedule
}
