package agy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	// StateFileName is where the manager remembers its last install and update
	// attempts inside the agent dir.
	InstallStateFile = "agy-update-state.json"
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
	return fileio.WriteAtomic(path, append(data, '\n'), 0o600)
}

// hasScriptTools reports whether the host has everything the official installer
// script needs: a shell plus the download, checksum and archive helpers it calls
// internally. When one is missing the script would fail halfway through, so the
// caller installs from the release manifest instead.
func (m *InstallManager) hasScriptTools() bool {
	switch m.GOOS {
	case goosLinux, goosDarwin:
		return m.hasTool("bash") &&
			(m.hasTool("curl") || m.hasTool("wget")) &&
			(m.hasTool("sha512sum") || m.hasTool("shasum")) &&
			m.hasTool("tar")
	case goosWindows:
		if m.powerShell() != "" {
			// The PowerShell installer downloads with curl and verifies the
			// checksum with certutil, so both are still required.
			return (m.hasTool("curl") || m.hasTool("curl.exe")) && m.hasTool("certutil")
		}
		return m.hasTool("cmd.exe") &&
			(m.hasTool("curl") || m.hasTool("curl.exe")) &&
			m.hasTool("findstr") &&
			m.hasTool("certutil")
	default:
		return false
	}
}

// hasTool reports whether name resolves on PATH.
func (m *InstallManager) hasTool(name string) bool {
	path, err := m.LookPath(name)
	return err == nil && strings.TrimSpace(path) != ""
}
