package llm

import (
	"context"
	"errors"
)

type FailoverRunnable func(model string) (bool, string)

type FailoverAttempt struct {
	Model  string
	Reason string
}

type FailoverExhaustedError struct {
	Slot     string
	Attempts []FailoverAttempt
}

func (e *FailoverExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	prefix := "all models exhausted"
	if e.Slot != "" {
		prefix = e.Slot + ": all models exhausted"
	}
	detail := FailoverFmtAttempts(e.Attempts)
	if detail == "" {
		return prefix
	}
	return prefix + " - " + detail
}

type FailoverWalkOptions struct {
	Slot     string
	List     []string
	Runnable FailoverRunnable
	Ledger   *FailoverLedger
	Try      func(model string) error
	OnSkip   func(model, reason string)
}

func FailoverWalk(ctx context.Context, o FailoverWalkOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Try == nil {
		return "", errors.New("failover: no walk function")
	}
	seen := make(map[string]bool, len(o.List))
	attempts := make([]FailoverAttempt, 0, len(o.List))
	for _, model := range o.List {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reason := skipReason(model, o); reason != "" {
			attempts = append(attempts, FailoverAttempt{Model: model, Reason: reason})
			notifySkip(o.OnSkip, model, reason)
			continue
		}
		err := o.Try(model)
		if err == nil {
			return model, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		kind := FailoverClassify(err)
		if kind == FailoverNone {
			return "", err
		}
		reason := FailoverLabel(kind)
		if reason == "" {
			reason = err.Error()
		}
		o.Ledger.Mark(model, kind, 0)
		attempts = append(attempts, FailoverAttempt{Model: model, Reason: reason})
		notifySkip(o.OnSkip, model, reason)
	}
	return "", &FailoverExhaustedError{Slot: o.Slot, Attempts: attempts}
}

func skipReason(model string, o FailoverWalkOptions) string {
	if o.Runnable != nil {
		if ok, reason := o.Runnable(model); !ok {
			if reason == "" {
				reason = FailoverLabelUnavailableText
			}
			return reason
		}
	}
	if ok, reason := o.Ledger.Usable(model); !ok {
		if reason == "" {
			reason = FailoverLabelUnavailableText
		}
		return reason
	}
	return ""
}

func notifySkip(onSkip func(model, reason string), model, reason string) {
	if onSkip != nil {
		onSkip(model, reason)
	}
}
