package core

import (
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
)

var (
	ErrNotFound         = errors.New("core: not found")
	ErrClosed           = errors.New("core: closed")
	ErrNilContext       = errors.New("core: nil context")
	ErrInvalidOption    = errors.New("core: invalid option")
	ErrInvalidExtension = errors.New("core: invalid extension")
	// ErrNoPrimaryModel reports that no model could be resolved for a request.
	// Every provider is just a model now, so the name is kept for compatibility.
	ErrNoPrimaryModel = errors.New("core: no model is available")
)

type ErrStageModel struct {
	Stage    string
	Attempts []failover.Attempt
}

func (e *ErrStageModel) Error() string {
	if e == nil {
		return ""
	}
	subject := "The stage"
	if label := StageLabel(e.Stage); label != "" {
		subject = label + " stage"
	}
	msg := subject + ": no runnable model"
	if len(e.Attempts) > 0 {
		msg += " — " + failover.FmtAttempts(e.Attempts)
	}
	return msg
}

func StageLabel(stage string) string {
	trimmed := strings.TrimSpace(stage)
	if trimmed == "" {
		return ""
	}
	return strings.ToUpper(trimmed[:1]) + trimmed[1:]
}
