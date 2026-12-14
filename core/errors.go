package core

import (
	"errors"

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

// ErrPrimaryModel reports that the primary model pool has no runnable model, so
// the run cannot start at all.
type ErrPrimaryModel struct {
	Attempts []failover.Attempt
}

func (e *ErrPrimaryModel) Error() string {
	if e == nil {
		return ""
	}
	msg := "Primary model: no runnable model"
	if len(e.Attempts) > 0 {
		msg += " — " + failover.FmtAttempts(e.Attempts)
	}
	return msg
}
