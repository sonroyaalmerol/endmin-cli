package failover_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

type accountSource struct {
	accounts []string
	err      error
}

func (s accountSource) APIKey(context.Context, string) (string, error) {
	return "", llm.ErrNoKey
}

func (s accountSource) Accounts(string) ([]string, error) {
	return s.accounts, s.err
}

func (s accountSource) Credential(context.Context, string, string) (llm.Credential, error) {
	return llm.Credential{}, nil
}

type accountMetrics struct {
	retries   []metrics.RetryRecord
	failovers []metrics.FailoverRecord
}

func (m *accountMetrics) RecordCall(context.Context, metrics.CallRecord)             {}
func (m *accountMetrics) RecordCompaction(context.Context, metrics.CompactionRecord) {}
func (m *accountMetrics) RecordToolCall(context.Context, metrics.ToolRecord)         {}
func (m *accountMetrics) RecordEvent(context.Context, metrics.HarnessEvent)          {}
func (m *accountMetrics) RecordRunInfo(context.Context, metrics.RunInfo)             {}
func (m *accountMetrics) RecordCacheTransition(context.Context, metrics.CacheTransition) {
}

func (m *accountMetrics) RecordRetry(_ context.Context, r metrics.RetryRecord) {
	m.retries = append(m.retries, r)
}

func (m *accountMetrics) RecordFailover(_ context.Context, r metrics.FailoverRecord) {
	m.failovers = append(m.failovers, r)
}

func threeAccounts() accountSource {
	return accountSource{accounts: []string{"default", "work", "other"}}
}

func TestWalkAccountsMovesToTheNextAccountOnRateLimit(t *testing.T) {
	recorder := &accountMetrics{}
	var tried []string
	var seenPin []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(ctx context.Context, account string) error {
			tried = append(tried, account)
			seenPin = append(seenPin, llm.AccountFor(ctx, "test"))
			if account == "default" {
				return &llm.HTTPError{Status: 429}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("WalkAccounts: %v", err)
	}
	if fmt.Sprint(tried) != "[default work]" {
		t.Fatalf("tried = %v, want [default work]", tried)
	}
	if fmt.Sprint(seenPin) != "[default work]" {
		t.Fatalf("pinned accounts = %v, want [default work]", seenPin)
	}
	if len(recorder.retries) != 1 {
		t.Fatalf("retries = %+v, want one", recorder.retries)
	}
	want := metrics.RetryRecord{Provider: "test", RequestModel: "m", Reason: "account", Attempt: 1}
	if recorder.retries[0] != want {
		t.Fatalf("retry = %+v, want %+v", recorder.retries[0], want)
	}
	if len(recorder.failovers) != 0 {
		t.Fatalf("failovers = %+v, want none", recorder.failovers)
	}
}

func TestWalkAccountsStopsOnRejectedRequest(t *testing.T) {
	recorder := &accountMetrics{}
	rejected := &llm.HTTPError{Status: 400, Body: "invalid request"}
	var tried []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return rejected
		},
	})
	if !errors.Is(err, rejected) {
		t.Fatalf("err = %v, want the rejected request error", err)
	}
	if fmt.Sprint(tried) != "[default]" {
		t.Fatalf("tried = %v, want [default]", tried)
	}
	if len(recorder.retries) != 0 {
		t.Fatalf("retries = %+v, want none", recorder.retries)
	}
}

func TestWalkAccountsKeepsTheAccountOnARefusal(t *testing.T) {
	for _, code := range []string{llm.CodeModelRegionUnavailable, llm.CodeContentPolicyRefused, llm.CodeUpstreamRefused} {
		t.Run(code, func(t *testing.T) {
			refusal := codedError(403, code)
			var tried []string
			err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
				Provider: "test",
				Model:    "m",
				Source:   threeAccounts(),
				Try: func(_ context.Context, account string) error {
					tried = append(tried, account)
					return refusal
				},
			})
			if !errors.Is(err, refusal) {
				t.Fatalf("err = %v, want the refusal", err)
			}
			if fmt.Sprint(tried) != "[default]" {
				t.Fatalf("tried = %v, want [default] because another account meets the same refusal", tried)
			}
		})
	}
}

func TestWalkAccountsContinuesOnAccountFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"no key", llm.ErrNoKey},
		{"auth", llm.ErrAuth},
		{"quota", &llm.HTTPError{Status: 402}},
		{"rate limit", &llm.HTTPError{Status: 429}},
		{"invalid key", &llm.HTTPError{Status: 401}},
		{"plan upgrade", codedError(403, upgradeRequired)},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var tried []string
			err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
				Provider: "test",
				Model:    "m",
				Source:   threeAccounts(),
				Try: func(_ context.Context, account string) error {
					tried = append(tried, account)
					if account == "default" {
						return tt.err
					}
					return nil
				},
			})
			if err != nil {
				t.Fatalf("WalkAccounts: %v", err)
			}
			if fmt.Sprint(tried) != "[default work]" {
				t.Fatalf("tried = %v, want [default work]", tried)
			}
		})
	}
}

func TestWalkAccountsStopsOnUnclassifiedError(t *testing.T) {
	recorder := &accountMetrics{}
	unclassified := errors.New("boom")
	tries := 0
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(context.Context, string) error {
			tries++
			return unclassified
		},
	})
	if !errors.Is(err, unclassified) {
		t.Fatalf("err = %v, want the unclassified error", err)
	}
	if tries != 1 {
		t.Fatalf("tries = %d, want 1", tries)
	}
	if len(recorder.retries) != 0 {
		t.Fatalf("retries = %+v, want none", recorder.retries)
	}
}

func TestWalkAccountsWithoutASourceTriesOnce(t *testing.T) {
	single := errors.New("quota exceeded")
	var tried []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return single
		},
	})
	if !errors.Is(err, single) {
		t.Fatalf("err = %v, want the try error", err)
	}
	if len(tried) != 1 || tried[0] != "" {
		t.Fatalf("tried = %v, want one empty account", tried)
	}
}

func TestWalkAccountsWithOneAccountTriesOnce(t *testing.T) {
	single := &llm.HTTPError{Status: 429}
	var tried []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   accountSource{accounts: []string{"default"}},
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return single
		},
	})
	if !errors.Is(err, single) {
		t.Fatalf("err = %v, want the try error", err)
	}
	if len(tried) != 1 || tried[0] != "" {
		t.Fatalf("tried = %v, want one empty account", tried)
	}
}

func TestWalkAccountsWithAnAccountListErrorTriesOnce(t *testing.T) {
	single := &llm.HTTPError{Status: 429}
	var tried []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   accountSource{accounts: []string{"default", "work"}, err: errors.New("read failed")},
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return single
		},
	})
	if !errors.Is(err, single) {
		t.Fatalf("err = %v, want the try error", err)
	}
	if len(tried) != 1 || tried[0] != "" {
		t.Fatalf("tried = %v, want one empty account", tried)
	}
}

func TestWalkAccountsTriesTheChooserAccountFirst(t *testing.T) {
	recorder := &accountMetrics{}
	ctx := llm.WithAccounts(t.Context(), func(string) string { return "other" })
	var tried []string
	var switches []string
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return llm.ErrAuth
		},
		OnSwitch: func(from, to, reason string) {
			switches = append(switches, from+"->"+to+"|"+reason)
		},
	})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want the last account's ErrAuth", err)
	}
	if fmt.Sprint(tried) != "[other default work]" {
		t.Fatalf("tried = %v, want [other default work]", tried)
	}
	if fmt.Sprint(switches) != "[other->default|authentication failed default->work|authentication failed]" {
		t.Fatalf("switches = %v", switches)
	}
	if len(recorder.retries) != 2 || recorder.retries[0].Attempt != 1 || recorder.retries[1].Attempt != 2 {
		t.Fatalf("retries = %+v, want attempts 1 and 2", recorder.retries)
	}
}

func TestWalkAccountsTriesOnlyAPinnedAccount(t *testing.T) {
	recorder := &accountMetrics{}
	ctx := llm.WithAccount(t.Context(), "test", "work")
	var tried []string
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return llm.ErrAuth
		},
	})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want the pinned account's ErrAuth", err)
	}
	if fmt.Sprint(tried) != "[work]" {
		t.Fatalf("tried = %v, want only the pinned account work", tried)
	}
	if len(recorder.retries) != 0 {
		t.Fatalf("retries = %+v, want none for a pinned account", recorder.retries)
	}
}

func TestWalkAccountsIgnoresAChosenAccountMissingFromTheSource(t *testing.T) {
	recorder := &accountMetrics{}
	ctx := llm.WithAccounts(t.Context(), func(string) string { return "stale" })
	var tried []string
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(_ context.Context, account string) error {
			tried = append(tried, account)
			return llm.ErrAuth
		},
	})
	if !errors.Is(err, llm.ErrAuth) {
		t.Fatalf("err = %v, want the last account's ErrAuth", err)
	}
	if fmt.Sprint(tried) != "[default work other]" {
		t.Fatalf("tried = %v, want source order [default work other]", tried)
	}
	if len(recorder.retries) != 2 {
		t.Fatalf("retries = %+v, want two switches across three accounts", recorder.retries)
	}
}

func TestWalkAccountsReportsTheSwitchReason(t *testing.T) {
	var switches []string
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(_ context.Context, account string) error {
			switch account {
			case "default":
				return &llm.HTTPError{Status: 429}
			case "work":
				return fmt.Errorf("start: %w", llm.ErrNoKey)
			}
			return nil
		},
		OnSwitch: func(from, to, reason string) {
			switches = append(switches, from+"->"+to+"|"+reason)
		},
	})
	if err != nil {
		t.Fatalf("WalkAccounts: %v", err)
	}
	want := "[default->work|rate limited work->other|no API key]"
	if fmt.Sprint(switches) != want {
		t.Fatalf("switches = %v, want %s", switches, want)
	}
}

func TestWalkAccountsReturnsTheLastError(t *testing.T) {
	first := &llm.HTTPError{Status: 429}
	second := fmt.Errorf("quota exceeded")
	last := fmt.Errorf("rate limit exceeded")
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(_ context.Context, account string) error {
			switch account {
			case "default":
				return first
			case "work":
				return second
			}
			return last
		},
	})
	if !errors.Is(err, last) {
		t.Fatalf("err = %v, want the last error", err)
	}
}

func TestWalkAccountsStopsWhenTheContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tries := 0
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(context.Context, string) error {
			tries++
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if tries != 0 {
		t.Fatalf("tries = %d, want 0", tries)
	}
}

func TestWalkAccountsStopsWhenTheContextIsCancelledDuringATry(t *testing.T) {
	recorder := &accountMetrics{}
	ctx, cancel := context.WithCancel(t.Context())
	switches := 0
	err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Metrics:  recorder,
		Try: func(context.Context, string) error {
			cancel()
			return llm.ErrAuth
		},
		OnSwitch: func(string, string, string) {
			switches++
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(recorder.retries) != 0 || switches != 0 {
		t.Fatalf("retries = %+v, switches = %d, want none after cancellation", recorder.retries, switches)
	}
}

func TestAccountsExhaustionNamesEveryAccountAndReason(t *testing.T) {
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(_ context.Context, account string) error {
			switch account {
			case "default":
				return &llm.HTTPError{Status: 429}
			case "work":
				return &llm.HTTPError{Status: 401}
			}
			return llm.ErrNoKey
		},
	})
	var exhausted *failover.AccountsExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want an AccountsExhaustedError", err)
	}
	wantFailures := []failover.AccountFailure{
		{Account: "default", Reason: "rate limited"},
		{Account: "work", Reason: "authentication failed"},
		{Account: "other", Reason: "no API key"},
	}
	if fmt.Sprint(exhausted.Failures) != fmt.Sprint(wantFailures) {
		t.Fatalf("failures = %v, want %v", exhausted.Failures, wantFailures)
	}
	want := "all 3 Test accounts failed: default rate limited, work authentication failed, other no API key: llm: no API key"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestAccountsExhaustionClassifiesAsTheLastAccountsFailure(t *testing.T) {
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(_ context.Context, account string) error {
			switch account {
			case "default":
				return &llm.HTTPError{Status: 429}
			case "work":
				return &llm.HTTPError{Status: 401}
			}
			return &llm.HTTPError{Status: 402}
		},
	})
	if err == nil {
		t.Fatal("WalkAccounts succeeded, want every account to fail")
	}
	if got := failover.Classify(err); got != failover.Quota {
		t.Fatalf("Classify = %v, want the last account's quota failure", got)
	}
}

func TestAccountsExhaustionIsTheLastError(t *testing.T) {
	err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{
		Provider: "test",
		Model:    "m",
		Source:   threeAccounts(),
		Try: func(_ context.Context, account string) error {
			switch account {
			case "default":
				return &llm.HTTPError{Status: 429}
			case "work":
				return llm.ErrAuth
			}
			return llm.ErrNoKey
		},
	})
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want the last account's ErrNoKey", err)
	}
}

func TestWalkAccountsNeedsATryFunction(t *testing.T) {
	if err := failover.WalkAccounts(t.Context(), failover.AccountWalkOptions{Provider: "test"}); err == nil {
		t.Fatal("WalkAccounts without Try succeeded, want an error")
	}
}
