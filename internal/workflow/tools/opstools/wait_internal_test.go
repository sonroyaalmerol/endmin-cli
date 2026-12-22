package opstools

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitAttemptNeverFollowsThePollInterval(t *testing.T) {
	if got := waitAttempt(time.Second); got != attemptTimeout {
		t.Fatalf("waitAttempt(1s) = %s, want %s", got, attemptTimeout)
	}
	if got := waitAttempt(time.Minute); got != time.Minute {
		t.Fatalf("waitAttempt(1m) = %s, want 1m", got)
	}
}

func TestWaitOnLetsAnAttemptOutlastThePollInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		status := newStatus(t.Context(), nil)
		defer status.stop()
		out, err := waitOn(t.Context(), "http://example.test", 5*time.Second, time.Second, status, func(ctx context.Context) (string, bool, error) {
			timer := time.NewTimer(1500 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return "", false, ctx.Err()
			case <-timer.C:
				return "HTTP 200", true, nil
			}
		})
		if err != nil || out.IsError || !strings.Contains(out.Text, "HTTP 200") {
			t.Fatalf("waitOn = %+v, %v; want a success when the attempt takes longer than the interval", out, err)
		}
	})
}
