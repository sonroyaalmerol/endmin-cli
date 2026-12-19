package base_test

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func TestBackoff(t *testing.T) {
	const (
		fifteenMinutes = 15 * time.Minute
		day            = 24 * time.Hour
	)
	tests := []struct {
		name      string
		start     time.Duration
		limit     time.Duration
		doublings int
		want      time.Duration
	}{
		{name: "no doublings", start: fifteenMinutes, limit: day, doublings: 0, want: fifteenMinutes},
		{name: "two doublings", start: fifteenMinutes, limit: day, doublings: 2, want: time.Hour},
		{name: "capped", start: fifteenMinutes, limit: day, doublings: 19, want: day},
		{name: "clamped after the last doubling", start: 20 * time.Minute, limit: time.Hour, doublings: 2, want: time.Hour},
		{name: "zero start", start: 0, limit: day, doublings: 5, want: 0},
		{name: "many doublings capped", start: fifteenMinutes, limit: time.Hour, doublings: 10_000, want: time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := base.Backoff(tt.start, tt.limit, tt.doublings); got != tt.want {
				t.Fatalf("Backoff(%v, %v, %d) = %v, want %v", tt.start, tt.limit, tt.doublings, got, tt.want)
			}
		})
	}
}

func TestBackoffWithoutLimitStaysPositive(t *testing.T) {
	if got := base.Backoff(15*time.Minute, 0, 10_000); got <= 0 {
		t.Fatalf("Backoff(15m, 0, 10000) = %v, want a positive delay without overflow", got)
	}
}
