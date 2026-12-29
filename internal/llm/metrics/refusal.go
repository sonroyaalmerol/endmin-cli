package metrics

import (
	"context"
	"errors"
	"io/fs"
)

// Why a call was refused or failed. Records hold no free text, so an error
// carries one of these from where it is made; see Because.
const (
	RefusedArguments   = "arguments"
	RefusedCancelled   = "cancelled"
	RefusedFormat      = "format"
	RefusedNoMatch     = "no_match"
	RefusedNotFound    = "not_found"
	RefusedOther       = "other"
	RefusedPolicy      = "policy"
	RefusedRules       = "rules"
	RefusedTimeout     = "timeout"
	RefusedUnchecked   = "unchecked"
	RefusedUnexplained = "unexplained"
	RefusedUnknownTool = "unknown_tool"
	RefusedUnread      = "unread"
	RefusedUnseen      = "unseen_ui"
)

type refusal struct {
	error
	reason string
}

func (r *refusal) Unwrap() error { return r.error }

// Because marks err with the reason its call is counted under. The message
// stays as it is.
func Because(reason string, err error) error {
	if err == nil {
		return nil
	}
	return &refusal{error: err, reason: reason}
}

// ReasonOf is the reason err was marked with, or what its kind says.
func ReasonOf(err error) string {
	var marked *refusal
	switch {
	case err == nil:
		return ""
	case errors.As(err, &marked):
		return marked.reason
	case errors.Is(err, fs.ErrNotExist):
		return RefusedNotFound
	case errors.Is(err, context.DeadlineExceeded):
		return RefusedTimeout
	case errors.Is(err, context.Canceled):
		return RefusedCancelled
	}
	return RefusedOther
}
