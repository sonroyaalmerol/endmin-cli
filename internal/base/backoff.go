package base

import (
	"context"
	"time"
)

const (
	maxBackoffShift = 62
	maxBackoffHalf  = time.Duration(1<<maxBackoffShift) / 2
)

// Backoff is start doubled doublings times, capped at limit when limit is
// positive. A start below 1 returns 0.
func Backoff(start, limit time.Duration, doublings int) time.Duration {
	if start <= 0 {
		return 0
	}
	delay := start
	for range doublings {
		if limit > 0 && delay >= limit {
			return limit
		}
		if delay > maxBackoffHalf {
			break
		}
		delay *= 2
	}
	if limit > 0 && delay > limit {
		return limit
	}
	return delay
}

// Sleep waits for delay, or until ctx ends.
func Sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
