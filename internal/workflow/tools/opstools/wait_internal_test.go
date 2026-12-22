package opstools

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func TestWaitForURLGivesEachAttemptLongerThanThePollInterval(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	go func() {
		select {
		case <-started:
			close(release)
		case <-t.Context().Done():
		}
	}()
	status := newStatus(t.Context(), nil)
	defer status.stop()
	out, err := waitForURLWithInterval(t.Context(), server.URL, waitArgs{}, time.Nanosecond, 5*time.Second, status)
	if err != nil || out.IsError || !strings.Contains(out.Text, "HTTP 200") {
		t.Fatalf("waitForURLWithInterval = %+v, %v; want a pass when the HTTP answer takes longer than the poll interval", out, err)
	}
}
