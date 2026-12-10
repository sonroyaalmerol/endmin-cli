package agyhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/atomicfile"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/filelock"
)

const stopReason = "stop"

var canonicalTools = []string{"read", "bash", "edit", "write", "workflow_start", "workflow_control", "workflow_handoff", "agy_worker", "implement_worker"}

type sessionFile struct {
	SessionID string         `json:"sessionId"`
	Cwd       string         `json:"cwd"`
	Entries   []ports.Entry  `json:"entries"`
	Nudges    map[string]int `json:"nudges,omitempty"`
	Active    []string       `json:"active"`
}

type queuedMessage struct {
	Text string
	Opts ports.SendOpts
}

type session struct {
	mu      sync.Mutex
	path    string
	st      sessionFile
	exists  bool
	outbox  []queuedMessage
	newID   func() string
	onError func(error)
}

func loadSessionFile(path string) (sessionFile, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return sessionFile{}, false, nil
	}
	if err != nil {
		return sessionFile{}, false, err
	}
	var st sessionFile
	if err := json.Unmarshal(data, &st); err != nil {
		return sessionFile{}, false, err
	}
	return st, true, nil
}

func saveSessionFile(path string, st sessionFile) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	return atomicfile.Write(path, data, fileMode)
}

func newSession(path string, st sessionFile, exists bool, newID func() string, onError func(error)) *session {
	if newID == nil {
		newID = randomID
	}
	if onError == nil {
		onError = func(error) {}
	}
	if st.SessionID == "" {
		st.SessionID = newID()
	}
	if len(st.Active) == 0 {
		st.Active = slices.Clone(canonicalTools)
	}
	return &session{path: path, st: st, exists: exists, newID: newID, onError: onError}
}

func (s *session) Exists() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exists
}

func (s *session) Path() string {
	return s.path
}

func lockPath(path string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(path)), locksDirName, filepath.Base(path)+lockFileExt)
}

func withFileLock(path string, fn func() error) (err error) {
	lock := lockPath(path)
	if err := os.MkdirAll(filepath.Dir(lock), dirMode); err != nil {
		return err
	}
	unlock, err := filelock.Lock(lock)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	return fn()
}

func (s *session) persistLocked() error {
	return withFileLock(s.path, func() error {
		if disk, found, err := loadSessionFile(s.path); err == nil && found {
			if s.st.Nudges == nil {
				s.st.Nudges = map[string]int{}
			}
			for key, count := range disk.Nudges {
				if count > s.st.Nudges[key] {
					s.st.Nudges[key] = count
				}
			}
		}
		if err := saveSessionFile(s.path, s.st); err != nil {
			return err
		}
		s.exists = true
		return nil
	})
}

func (s *session) fail(err error) {
	s.onError(err)
}

func (s *session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.SessionID
}

func (s *session) Cwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Cwd
}

func (s *session) IsIdle() bool {
	return true
}

func (s *session) WaitForIdle(context.Context) error {
	return nil
}

func (s *session) LastAssistantStop() string {
	return stopReason
}

func (s *session) CustomEntries(customType string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []json.RawMessage
	for _, entry := range s.st.Entries {
		if entry.Type == customType {
			out = append(out, slices.Clone(entry.Data))
		}
	}
	return out
}

func (s *session) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Entries = append(s.st.Entries, ports.Entry{Type: customType, Data: raw})
	if err := s.persistLocked(); err != nil {
		s.fail(err)
	}
}

func (s *session) SendUserMessage(text string, opts ports.SendOpts) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outbox = append(s.outbox, queuedMessage{Text: text, Opts: opts})
}

func (s *session) NewSession(ctx context.Context, spec ports.NewSessionSpec) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.newID()
	s.st.SessionID = id
	s.st.Entries = slices.Clone(spec.Entries)
	if s.st.Entries == nil {
		s.st.Entries = []ports.Entry{}
	}
	if err := s.persistLocked(); err != nil {
		return false, err
	}
	if spec.Setup != nil {
		if err := spec.Setup(id); err != nil {
			return false, err
		}
	}
	if spec.Send != nil {
		s.outbox = append(s.outbox, queuedMessage{Text: spec.Send.Text, Opts: spec.Send.Opts})
	}
	return false, nil
}

func (s *session) Active() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.st.Active) == 0 {
		return slices.Clone(canonicalTools)
	}
	return slices.Clone(s.st.Active)
}

func (s *session) SetActive(names []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Active = slices.Clone(names)
	return s.persistLocked()
}

func (s *session) Nudges(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Nudges[sessionID]
}

func (s *session) BumpNudge(sessionID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Nudges == nil {
		s.st.Nudges = map[string]int{}
	}
	var count int
	err := withFileLock(s.path, func() error {
		disk, found, err := loadSessionFile(s.path)
		if err != nil {
			return err
		}
		next := s.st
		if found {
			next = disk
			if next.Nudges == nil {
				next.Nudges = map[string]int{}
			}
		}
		count = max(s.st.Nudges[sessionID], disk.Nudges[sessionID]) + 1
		next.Nudges[sessionID] = count
		if err := saveSessionFile(s.path, next); err != nil {
			return err
		}
		s.st.Nudges[sessionID] = count
		s.exists = true
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *session) take() (queuedMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.outbox) == 0 {
		return queuedMessage{}, false
	}
	msg := s.outbox[0]
	s.outbox[0] = queuedMessage{}
	s.outbox = s.outbox[1:]
	if len(s.outbox) == 0 {
		s.outbox = nil
	}
	return msg, true
}

func (s *session) pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.outbox)
}

func (s *session) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outbox = nil
}
