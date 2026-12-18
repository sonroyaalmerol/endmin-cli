package failover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

type AccountFailure struct {
	Account string
	Reason  string
}

type AccountsExhaustedError struct {
	Provider string
	Failures []AccountFailure
	Last     error
}

func (e *AccountsExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	parts := make([]string, 0, len(e.Failures))
	for _, failure := range e.Failures {
		parts = append(parts, failure.Account+" "+failure.Reason)
	}
	message := fmt.Sprintf("all %d %s accounts failed", len(e.Failures), ProviderLabel(e.Provider))
	if len(parts) > 0 {
		message += ": " + strings.Join(parts, ", ")
	}
	if e.Last != nil {
		message += ": " + e.Last.Error()
	}
	return message
}

func (e *AccountsExhaustedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Last
}

type AccountWalkOptions struct {
	Provider string
	Model    string
	Source   llm.AccountSource
	Metrics  metrics.Recorder
	Try      func(ctx context.Context, account string) error
	OnSwitch func(from, to, reason string)
}

func WalkAccounts(ctx context.Context, o AccountWalkOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.Try == nil {
		return errors.New("failover: no account walk function")
	}
	if account, pinned := llm.PinnedAccount(ctx, o.Provider); pinned {
		return o.Try(ctx, account)
	}
	order := accountOrder(ctx, o)
	if len(order) < 2 {
		return o.Try(ctx, "")
	}
	recorder := metrics.OrNop(o.Metrics)
	failures := make([]AccountFailure, 0, len(order))
	var last error
	for index, account := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := o.Try(llm.WithAccount(ctx, o.Provider, account), account)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		last = err
		kind := Classify(err)
		if !accountFailoverKind(kind) {
			return err
		}
		_, reason := FailureText(err, kind)
		failures = append(failures, AccountFailure{Account: account, Reason: reason})
		if index == len(order)-1 {
			break
		}
		recorder.RecordRetry(ctx, metrics.RetryRecord{
			Provider:     o.Provider,
			RequestModel: o.Model,
			Reason:       "account",
			Attempt:      index + 1,
		})
		if o.OnSwitch != nil {
			o.OnSwitch(account, order[index+1], reason)
		}
	}
	return &AccountsExhaustedError{Provider: o.Provider, Failures: failures, Last: last}
}

func accountOrder(ctx context.Context, o AccountWalkOptions) []string {
	if o.Source == nil {
		return nil
	}
	accounts, err := o.Source.Accounts(o.Provider)
	if err != nil || len(accounts) < 2 {
		return nil
	}
	chosen := llm.AccountFor(ctx, o.Provider)
	order := make([]string, 0, len(accounts))
	if chosen != "" && slices.Contains(accounts, chosen) {
		order = append(order, chosen)
	}
	for _, account := range accounts {
		if account == "" || slices.Contains(order, account) {
			continue
		}
		order = append(order, account)
	}
	return order
}

func accountFailoverKind(kind Kind) bool {
	switch kind {
	case NoKey, Auth, Quota, RateLimit:
		return true
	}
	return false
}
