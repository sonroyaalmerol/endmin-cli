package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	// StateFileName is where the manager remembers its last install and update
	// attempts inside the agent dir.
	AgyInstallStateFile = "agy-update-state.json"
	// LockFileName serializes installs and updates across processes.
	LockFileName = "agy-manage.lock"
)

// updateState is what survives a restart: when the manager last attempted an
// update and when that attempt last succeeded. A failed attempt still records
// LastAttemptAt, so an offline host does not pay a timeout on every start.
type updateState struct {
	LastAttemptAt time.Time `json:"last_attempt_at"`
	LastSuccessAt time.Time `json:"last_success_at"`
	// ConsecutiveFailures counts failed installs and updates since the last
	// success, so the next attempt can be delayed exponentially. It is omitted
	// from the JSON when zero, which keeps files written by older releases
	// byte-identical.
	ConsecutiveFailures int `json:"consecutive_failures,omitempty"`
	// NextRetryAt is the earliest time the backoff allows another attempt.
	NextRetryAt time.Time `json:"next_retry_at,omitempty"`
}

// loadState reads the persisted state. A missing file is not an error: it means
// the manager never ran here. A corrupt file is reported so the caller can log
// it, but it is treated as the zero state so a broken file never blocks a start.
func loadState(path string) (updateState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return updateState{}, nil
		}
		return updateState{}, err
	}
	var state updateState
	if err := json.Unmarshal(data, &state); err != nil {
		return updateState{}, err
	}
	return state, nil
}

// saveState persists the state atomically, so an interrupted write leaves the
// previous timestamps intact instead of a truncated file.
func saveState(path string, state updateState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return base.WriteFileAtomic(path, append(data, '\n'), 0o600)
}
