package failover

import (
	"context"
	"errors"
)

type Runnable func(model string) (bool, string)

type Attempt struct {
	Model  string
	Reason string
}

type ExhaustedError struct {
	Slot     string
	Attempts []Attempt
}

func (e *ExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	prefix := "all models exhausted"
	if e.Slot != "" {
		prefix = e.Slot + ": all models exhausted"
	}
	detail := FmtAttempts(e.Attempts)
	if detail == "" {
		return prefix
	}
	return prefix + " - " + detail
}

type WalkOptions struct {
	Slot     string
	List     []string
	Runnable Runnable
	Ledger   *Ledger
	Try      func(model string) error
	OnSkip   func(model, reason string)
}

func Walk(ctx context.Context, o WalkOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Try == nil {
		return "", errors.New("failover: no walk function")
	}
	seen := make(map[string]bool, len(o.List))
	attempts := make([]Attempt, 0, len(o.List))
	for _, model := range o.List {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reason := skipReason(model, o); reason != "" {
			attempts = append(attempts, Attempt{Model: model, Reason: reason})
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
		kind := Classify(err)
		if kind == None {
			return "", err
		}
		reason := Label(kind)
		if reason == "" {
			reason = err.Error()
		}
		o.Ledger.Mark(model, kind, 0)
		attempts = append(attempts, Attempt{Model: model, Reason: reason})
		notifySkip(o.OnSkip, model, reason)
	}
	return "", &ExhaustedError{Slot: o.Slot, Attempts: attempts}
}

func skipReason(model string, o WalkOptions) string {
	if o.Runnable != nil {
		if ok, reason := o.Runnable(model); !ok {
			if reason == "" {
				reason = LabelUnavailableText
			}
			return reason
		}
	}
	if ok, reason := o.Ledger.Usable(model); !ok {
		if reason == "" {
			reason = LabelUnavailableText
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
