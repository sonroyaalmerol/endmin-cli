package implement

import (
	"context"
	"errors"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

func TestImplementFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		result ImplementResult
		err    error
		want   string
	}{
		{name: "done", result: ImplementResult{OK: true}, want: worker.Done},
		{name: "failed with error", err: errors.New("worker crashed"), want: "failed" + ": worker crashed"},
		{name: "cancelled", err: context.Canceled, want: worker.Killed},
		{name: "timed out", err: context.DeadlineExceeded, want: worker.Killed},
		{name: "killed", result: ImplementResult{Killed: true}, want: worker.Killed},
		{name: "not ok", result: ImplementResult{Error: "overloaded"}, want: "failed" + ": overloaded"},
		{name: "not ok without error", result: ImplementResult{}, want: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := implementFeedSummary(tc.result, tc.err); got != tc.want {
				t.Fatalf("implementFeedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}
