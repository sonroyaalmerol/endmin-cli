package llm

import (
	"testing"
	"time"
)

func TestCacheTTLFollowsTheRetention(t *testing.T) {
	cases := map[string]time.Duration{
		"":      5 * time.Minute,
		"short": 5 * time.Minute,
		"none":  5 * time.Minute,
		"long":  time.Hour,
		"LONG":  time.Hour,
	}
	for retention, want := range cases {
		if got := CacheTTL(retention); got != want {
			t.Errorf("CacheTTL(%q) = %v, want %v", retention, got, want)
		}
	}
}
