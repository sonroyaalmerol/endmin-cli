package agent

import "time"

// CaptureColdTimers replaces the cold-cache timer with one that records its
// callback instead of waiting for the TTL, and returns the recorded callbacks
// and a restore function.
func CaptureColdTimers() (fire func() int, restore func()) {
	var pending []func()
	afterFunc = func(_ time.Duration, f func()) *time.Timer {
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
	return fire, func() { afterFunc = time.AfterFunc }
}
