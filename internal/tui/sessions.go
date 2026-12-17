package tui

import (
	"encoding/json"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// Sessions keeps the terminal sessions that can be resumed. They live where
// the runs do, which need not be this machine.
type Sessions interface {
	Create(cwd string, addDirs []string, title string) (Journal, error)
	Open(path string) (Journal, settings.SessionLog, error)
	List(cwd string, all bool) ([]settings.SessionInfo, error)
	Latest(cwd string) (*settings.SessionInfo, error)
}

// Journal records one session as it goes. Writes may be sent on without
// waiting; Err reports the first one that failed.
type Journal interface {
	AppendBlock(raw json.RawMessage) error
	AppendCheckpoint(raw json.RawMessage) error
	TurnStart() error
	TurnEnd() error
	SetName(title string) error
	Close(clean bool) error
	Err() error
	Path() string
	ID() string
}

// LocalSessions keeps sessions in store, on this machine.
func LocalSessions(store *settings.SessionStore) Sessions {
	return localSessions{store: store}
}

type localSessions struct {
	store *settings.SessionStore
}

func (s localSessions) Create(cwd string, addDirs []string, title string) (Journal, error) {
	journal, err := s.store.Create(cwd, addDirs, title)
	if err != nil {
		return nil, err
	}
	return journal, nil
}

func (s localSessions) Open(path string) (Journal, settings.SessionLog, error) {
	journal, log, err := s.store.Open(path)
	if err != nil {
		return nil, log, err
	}
	return journal, log, nil
}

func (s localSessions) List(cwd string, all bool) ([]settings.SessionInfo, error) {
	return s.store.List(cwd, all)
}

func (s localSessions) Latest(cwd string) (*settings.SessionInfo, error) {
	return s.store.Latest(cwd)
}

func localIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
