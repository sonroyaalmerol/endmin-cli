package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		result Result
		want   string
	}{
		{name: "done", result: Result{Code: 0}, want: FeedDone},
		{name: "failed with error", err: errors.New("discovery needs a commit"), want: FeedFailed + ": discovery needs a commit"},
		{name: "failed with code and stderr", result: Result{Code: 2, Stderr: "429 quota\n"}, want: FeedFailed + ": 429 quota"},
		{name: "failed with code only", result: Result{Code: 1}, want: FeedFailed},
		{name: "killed", result: Result{Killed: true, Code: 137}, want: FeedKilled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := feedSummary(tc.err, tc.result); got != tc.want {
				t.Fatalf("feedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFeedSummaryClipsLongDetail(t *testing.T) {
	long := fmt.Sprintf("%0400d", 0)
	got := feedSummary(errors.New(long), Result{})
	if got == FeedFailed+": "+long {
		t.Fatalf("detail was not clipped: %d chars", len(got))
	}
	if len([]rune(got)) > len(FeedFailed)+2+clipWidth {
		t.Fatalf("clipped summary = %d runes", len([]rune(got)))
	}
}

func TestImplementFeedSummary(t *testing.T) {
	cases := []struct {
		name   string
		result ImplementResult
		err    error
		want   string
	}{
		{name: "done", result: ImplementResult{OK: true}, want: FeedDone},
		{name: "failed with error", err: errors.New("worker crashed"), want: FeedFailed + ": worker crashed"},
		{name: "cancelled", err: context.Canceled, want: FeedKilled},
		{name: "timed out", err: context.DeadlineExceeded, want: FeedKilled},
		{name: "killed", result: ImplementResult{Killed: true}, want: FeedKilled},
		{name: "not ok", result: ImplementResult{Error: "overloaded"}, want: FeedFailed + ": overloaded"},
		{name: "not ok without error", result: ImplementResult{}, want: FeedFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := implementFeedSummary(tc.result, tc.err); got != tc.want {
				t.Fatalf("implementFeedSummary = %q, want %q", got, tc.want)
			}
		})
	}
}
