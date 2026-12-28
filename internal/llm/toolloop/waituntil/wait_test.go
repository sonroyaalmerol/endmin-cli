package waituntil

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/localshell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func TestWaitCommandOutcomeReportsContextErrorBeforeStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ok, stop, err := waitCommandOutcome(ctx, process.RunResult{}, ctx.Err())
	if ok || stop || !errors.Is(err, context.Canceled) {
		t.Fatalf("waitCommandOutcome = %v, %v, %v; want context.Canceled without stop", ok, stop, err)
	}
}

func TestWaitCommandOutcomeStopsOnProgramStartError(t *testing.T) {
	_, ok, stop, err := waitCommandOutcome(context.Background(), process.RunResult{}, errors.New("exec: not found"))
	if ok || !stop || err != nil {
		t.Fatalf("waitCommandOutcome = %v, %v, %v; want stop with no error", ok, stop, err)
	}
}

func TestWaitCommandOutcomePassesWhenCleanupFailsAfterRun(t *testing.T) {
	detail, ok, stop, err := waitCommandOutcome(context.Background(), process.RunResult{Started: true, Stdout: "ready\n"}, errors.New("cleanup failed"))
	if !ok || stop || err != nil || detail != "ready" {
		t.Fatalf("waitCommandOutcome = %q, %v, %v, %v; want the finished run reported as passing", detail, ok, stop, err)
	}
}

func TestWaitCommandAttemptCountsAttemptTimeoutAsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		want := "did not finish within " + defaultWaitAttempt.String()
		detail, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
		})
		if err != nil || ok || stop || !strings.Contains(detail, want) {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want a failed attempt after %s", detail, ok, stop, err, defaultWaitAttempt)
		}
		detail, ok, stop, err = waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err(), Stdout: "waiting for server\n"}, nil
		})
		if err != nil || ok || stop || !strings.Contains(detail, want) || !strings.Contains(detail, "waiting for server") {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want the timeout message with the partial output", detail, ok, stop, err)
		}
	})
}

func TestWaitCommandAttemptOutlastsThePollInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		detail, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			time.Sleep(2 * time.Second)
			if ctx.Err() != nil {
				return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
			}
			return process.RunResult{Started: true, Stdout: "ready\n"}, nil
		})
		if err != nil || !ok || stop || detail != "ready" {
			t.Fatalf("waitCommandAttempt = %q, %v, %v, %v; want a pass after a 2s check with a 1s poll interval", detail, ok, stop, err)
		}
	})
}

func TestWaitHTTPAttemptOutlastsThePollInterval(t *testing.T) {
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
	out, err := waitHTTP(t.Context(), waitArgs{URL: server.URL}, time.Nanosecond, 5*time.Second)
	if err != nil || !strings.Contains(out, "It is so") {
		t.Fatalf("waitHTTP = %q, %v; want a pass when the answer takes longer than the poll interval", out, err)
	}
}

func TestWaitAttemptNeverFollowsThePollInterval(t *testing.T) {
	if got := waitAttempt(time.Second); got != defaultWaitAttempt {
		t.Fatalf("waitAttempt(1s) = %s, want %s", got, defaultWaitAttempt)
	}
	if got := waitAttempt(time.Minute); got != time.Minute {
		t.Fatalf("waitAttempt(1m) = %s, want 1m", got)
	}
}

func TestWaitCommandAttemptKeepsPollTimeoutError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pollCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, ok, stop, err := waitCommandAttempt(pollCtx, time.Second, func(ctx context.Context) (process.RunResult, error) {
			<-ctx.Done()
			return process.RunResult{Started: true, ContextErr: ctx.Err()}, nil
		})
		if ok || stop || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waitCommandAttempt = %v, %v, %v; want the poll deadline kept", ok, stop, err)
		}
	})
}

func TestWaitCommandArgsRejectsNonShDialect(t *testing.T) {
	if _, err := waitCommandArgs(localshell.Command{Dialect: shell.PowerShell, Args: []string{"powershell", "-Command", "x"}}); !errors.Is(err, ErrWaitShell) {
		t.Fatalf("err = %v, want ErrWaitShell", err)
	}
}

func TestWaitCommandRetriesAfterNonzeroExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		started := time.Now()
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: 3 * time.Second}, func(attemptCtx context.Context) (string, bool, bool, error) {
			attempts++
			code := 1
			if attempts > 1 {
				code = 0
			}
			return waitCommandOutcome(attemptCtx, process.RunResult{Code: code}, nil)
		})
		out, reportErr := waitReport("test -f ready", started, result, err)
		if reportErr != nil || !strings.Contains(out, "2 attempts") {
			t.Fatalf("waitReport = %q, %v; want a pass on the second attempt", out, reportErr)
		}
	})
}

func TestWaitReportTimesOutAfterCommandFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		result, err := probe.Poll(t.Context(), probe.PollConfig{Interval: time.Second, Timeout: time.Second}, func(attemptCtx context.Context) (string, bool, bool, error) {
			return waitCommandOutcome(attemptCtx, process.RunResult{Code: 1}, nil)
		})
		_, reportErr := waitReport("false", started, result, err)
		if !errors.Is(reportErr, ErrWaitTimeout) {
			t.Fatalf("waitReport error = %v, want ErrWaitTimeout", reportErr)
		}
	})
}
