package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/housekeep"
)

type headerRecord struct {
	Type    string    `json:"type"`
	T       time.Time `json:"t"`
	Version int       `json:"v"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Title   string    `json:"title,omitempty"`
}

type blockRecord struct {
	Type  string          `json:"type"`
	T     time.Time       `json:"t"`
	Block json.RawMessage `json:"block"`
}

type checkpointRecord struct {
	Type       string          `json:"type"`
	T          time.Time       `json:"t"`
	Checkpoint json.RawMessage `json:"checkpoint"`
}

type turnRecord struct {
	Type  string    `json:"type"`
	T     time.Time `json:"t"`
	State string    `json:"state"`
}

type closeRecord struct {
	Type string    `json:"type"`
	T    time.Time `json:"t"`
}

type nameRecord struct {
	Type  string    `json:"type"`
	T     time.Time `json:"t"`
	Title string    `json:"title"`
}

type SessionJournal struct {
	path   string
	id     string
	header SessionHeader
	file   *os.File
	ch     chan []byte
	done   chan struct{}
	unlock func() error
	wg     sync.WaitGroup

	sendMu sync.Mutex
	closed bool

	mu  sync.Mutex
	err error
}

func (s *SessionStore) Create(cwd string, addDirs []string, title string) (*SessionJournal, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return nil, ErrNoDir
	}
	dir := filepath.Join(s.Dir, dirName(cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	id, err := base.RandomHex(8)
	if err != nil {
		return nil, err
	}
	created := time.Now().UTC()
	path := filepath.Join(dir, created.Format("20060102T150405Z")+"_"+id+journalSuffix)
	unlock, err := lockJournal(path)
	if err != nil {
		return nil, err
	}
	header := SessionHeader{
		Version: headerVersion,
		ID:      id,
		Created: created,
		Cwd:     cwd,
		AddDirs: addDirs,
		Title:   truncateTitle(title),
	}
	line, err := encode(headerRecord{
		Type:    recordHeader,
		T:       created,
		Version: header.Version,
		ID:      header.ID,
		Created: header.Created,
		Cwd:     header.Cwd,
		AddDirs: header.AddDirs,
		Title:   header.Title,
	})
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	if _, err := file.Write(line); err != nil {
		return nil, errors.Join(err, file.Close(), unlock())
	}
	if err := file.Sync(); err != nil {
		return nil, errors.Join(err, file.Close(), unlock())
	}
	if err := syncDir(dir); err != nil {
		return nil, errors.Join(err, file.Close(), unlock())
	}
	return start(path, file, header, unlock), nil
}

func OpenSessionStore(path string) (*SessionJournal, SessionLog, error) {
	path = strings.TrimSuffix(path, housekeep.Suffix)
	unlock, err := lockJournal(path)
	if err != nil {
		return nil, SessionLog{}, err
	}
	if err := unpackJournal(path); err != nil {
		return nil, SessionLog{}, errors.Join(err, unlock())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, SessionLog{}, errors.Join(err, unlock())
	}
	log, valid := parseLog(data)
	if log.Header.ID == "" {
		return nil, SessionLog{}, errors.Join(ErrInvalid, unlock())
	}
	if valid != len(data) {
		if err := os.Truncate(path, int64(valid)); err != nil {
			return nil, SessionLog{}, errors.Join(err, unlock())
		}
		if err := syncFile(path); err != nil {
			return nil, SessionLog{}, errors.Join(err, unlock())
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, SessionLog{}, errors.Join(err, unlock())
	}
	return start(path, file, log.Header, unlock), log, nil
}

func ReadSession(path string) (SessionLog, error) {
	data, err := housekeep.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !housekeep.Compressed(path) {
		data, err = housekeep.ReadFile(path + housekeep.Suffix)
	}
	if err != nil {
		return SessionLog{}, err
	}
	log, _ := parseLog(data)
	if log.Header.ID == "" {
		return log, ErrInvalid
	}
	return log, nil
}

func (j *SessionJournal) AppendBlock(raw json.RawMessage) error {
	return j.append(blockRecord{Type: recordBlock, T: time.Now().UTC(), Block: raw})
}

func (j *SessionJournal) AppendCheckpoint(raw json.RawMessage) error {
	return j.append(checkpointRecord{Type: recordCheckpoint, T: time.Now().UTC(), Checkpoint: raw})
}

func (j *SessionJournal) TurnStart() error {
	return j.append(turnRecord{Type: recordTurn, T: time.Now().UTC(), State: turnStart})
}

func (j *SessionJournal) TurnEnd() error {
	return j.append(turnRecord{Type: recordTurn, T: time.Now().UTC(), State: turnEnd})
}

func (j *SessionJournal) SetName(title string) error {
	return j.append(nameRecord{Type: recordName, T: time.Now().UTC(), Title: truncateTitle(title)})
}

func (j *SessionJournal) Close(clean bool) error {
	j.sendMu.Lock()
	if j.closed {
		j.sendMu.Unlock()
		j.wg.Wait()
		return j.Err()
	}
	j.closed = true
	if clean {
		line, err := encode(closeRecord{Type: recordClose, T: time.Now().UTC()})
		if err != nil {
			j.setErr(err)
		} else {
			select {
			case j.ch <- line:
			case <-j.done:
			}
		}
	}
	close(j.ch)
	j.sendMu.Unlock()
	j.wg.Wait()
	closeErr := errors.Join(j.file.Sync(), j.file.Close(), j.unlock())
	j.setErr(closeErr)
	return errors.Join(j.Err(), closeErr)
}

func (j *SessionJournal) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *SessionJournal) Path() string {
	return j.path
}

func (j *SessionJournal) ID() string {
	return j.id
}

func (j *SessionJournal) append(value any) error {
	line, err := encode(value)
	if err != nil {
		return err
	}
	j.sendMu.Lock()
	defer j.sendMu.Unlock()
	if j.closed {
		return j.Err()
	}
	select {
	case j.ch <- line:
		return nil
	case <-j.done:
		return j.Err()
	}
}

func (j *SessionJournal) setErr(err error) {
	if err == nil {
		return
	}
	j.mu.Lock()
	j.err = errors.Join(j.err, err)
	j.mu.Unlock()
}

func (j *SessionJournal) run() {
	failed := false
	for line := range j.ch {
		if failed {
			continue
		}
		if _, err := j.file.Write(line); err != nil {
			j.setErr(err)
			failed = true
			continue
		}
		if err := j.file.Sync(); err != nil {
			j.setErr(err)
			failed = true
		}
	}
	close(j.done)
}

func start(path string, file *os.File, header SessionHeader, unlock func() error) *SessionJournal {
	j := &SessionJournal{
		path:   path,
		id:     header.ID,
		header: header,
		file:   file,
		ch:     make(chan []byte, channelBuffer),
		done:   make(chan struct{}),
		unlock: unlock,
	}
	j.wg.Go(j.run)
	return j
}

func dirName(cwd string) string {
	trimmed := strings.TrimLeft(cwd, `/\`)
	return dirPrefix + dirNameReplacer.Replace(trimmed) + dirPrefix
}

func truncateTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	runes := []rune(trimmed)
	if len(runes) <= titleLimit {
		return trimmed
	}
	return string(runes[:titleLimit])
}

func lockJournal(path string) (func() error, error) {
	unlock, err := base.TryLockFile(path + lockSuffix)
	if err != nil {
		if errors.Is(err, base.ErrLocked) {
			return nil, ErrSessionInUse
		}
		return nil, err
	}
	return unlock, nil
}

func encode(value any) ([]byte, error) {
	line, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func parseLog(data []byte) (SessionLog, int) {
	var log SessionLog
	offset := 0
	for offset < len(data) {
		index := bytes.IndexByte(data[offset:], '\n')
		if index < 0 {
			break
		}
		line := bytes.TrimSpace(data[offset : offset+index])
		next := offset + index + 1
		if len(line) == 0 {
			offset = next
			continue
		}
		if !json.Valid(line) {
			break
		}
		applyRecord(&log, line)
		offset = next
	}
	return log, offset
}

func applyRecord(log *SessionLog, line []byte) {
	var kind struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &kind); err != nil {
		return
	}
	if kind.Type != recordHeader && kind.Type != recordClose {
		log.Clean = false
	}
	switch kind.Type {
	case recordHeader:
		var record headerRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return
		}
		log.Header = SessionHeader{
			Version: record.Version,
			ID:      record.ID,
			Created: record.Created,
			Cwd:     record.Cwd,
			AddDirs: record.AddDirs,
			Title:   record.Title,
		}
	case recordBlock:
		var record blockRecord
		if err := json.Unmarshal(line, &record); err != nil || len(record.Block) == 0 {
			return
		}
		log.Blocks = append(log.Blocks, record.Block)
	case recordCheckpoint:
		var record checkpointRecord
		if err := json.Unmarshal(line, &record); err != nil || len(record.Checkpoint) == 0 {
			return
		}
		log.Checkpoint = record.Checkpoint
	case recordTurn:
		var record turnRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return
		}
		log.Interrupted = record.State == turnStart
	case recordClose:
		log.Clean = true
	case recordName:
		var record nameRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return
		}
		log.Header.Title = record.Title
	}
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (s *SessionStore) Open(path string) (*SessionJournal, SessionLog, error) {
	return OpenSessionStore(path)
}

func (s *SessionStore) Read(path string) (SessionLog, error) {
	return ReadSession(path)
}
