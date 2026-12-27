package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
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

type Journal struct {
	path   string
	header Header
	now    func() time.Time
	write  func(line, header []byte, at time.Time) error
	close  func() error

	mu     sync.Mutex
	closed bool
	err    error
}

func (s *Store) Create(cwd string, addDirs []string, title string) (*Journal, error) {
	log, err := s.open()
	if err != nil {
		return nil, err
	}
	journal, err := s.create(log, cwd, addDirs, title)
	if err != nil {
		return nil, errors.Join(err, log.Close())
	}
	return journal, nil
}

func (s *Store) create(log *stream.Log, cwd string, addDirs []string, title string) (*Journal, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	id, err := base.RandomHex(8)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.Dir, id)
	unlock, err := lockJournal(path)
	if err != nil {
		return nil, err
	}
	created := s.now().UTC()
	header := Header{
		Version: headerVersion,
		ID:      id,
		Created: created,
		Cwd:     cwd,
		AddDirs: addDirs,
		Title:   truncateTitle(title),
	}
	journal := s.journal(log, path, header, unlock)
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
	meta, err := json.Marshal(header)
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	if err := journal.write(line, meta, created); err != nil {
		return nil, errors.Join(err, unlock())
	}
	return journal, nil
}

func (s *Store) journal(log *stream.Log, path string, header Header, unlock func() error) *Journal {
	id := pathID(path)
	return &Journal{
		path:   path,
		header: header,
		now:    s.now,
		write: func(line, meta []byte, at time.Time) error {
			return log.Update(func(w stream.Writer) error {
				if _, err := w.Append(id, line, at); err != nil || meta == nil {
					return err
				}
				return w.SetMeta(id, meta)
			})
		},
		close: func() error { return errors.Join(unlock(), log.Close()) },
	}
}

func Open(path string) (*Journal, Log, error) {
	store := &Store{Dir: filepath.Dir(path)}
	streams, err := store.open()
	if err != nil {
		return nil, Log{}, err
	}
	journal, log, err := store.resume(streams, path)
	if err != nil {
		return nil, Log{}, errors.Join(err, streams.Close())
	}
	return journal, log, nil
}

func (s *Store) resume(streams *stream.Log, path string) (*Journal, Log, error) {
	if _, err := streams.Meta(pathID(path)); err != nil {
		return nil, Log{}, err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, Log{}, err
	}
	unlock, err := lockJournal(path)
	if err != nil {
		return nil, Log{}, err
	}
	log, err := readLog(streams, filepath.Base(path))
	if err != nil {
		return nil, Log{}, errors.Join(err, unlock())
	}
	return s.journal(streams, path, log.Header, unlock), log, nil
}

func Read(path string) (_ Log, err error) {
	store := &Store{Dir: filepath.Dir(path)}
	streams, err := store.open()
	if err != nil {
		return Log{}, err
	}
	defer base.JoinErr(&err, streams.Close)
	if _, err := streams.Meta(pathID(path)); err != nil {
		return Log{}, err
	}
	return readLog(streams, filepath.Base(path))
}

func readLog(streams *stream.Log, id string) (Log, error) {
	content, err := streams.Reader(streamID(id), math.MaxInt64)
	if err != nil {
		return Log{}, err
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return Log{}, err
	}
	log, _ := parseLog(data)
	if log.Header.ID == "" {
		return log, ErrInvalid
	}
	return log, nil
}

func (j *Journal) AppendBlock(raw json.RawMessage) error {
	at := j.now().UTC()
	return j.append(blockRecord{Type: recordBlock, T: at, Block: raw}, at)
}

func (j *Journal) AppendCheckpoint(raw json.RawMessage) error {
	at := j.now().UTC()
	return j.append(checkpointRecord{Type: recordCheckpoint, T: at, Checkpoint: raw}, at)
}

func (j *Journal) TurnStart() error {
	at := j.now().UTC()
	return j.append(turnRecord{Type: recordTurn, T: at, State: turnStart}, at)
}

func (j *Journal) TurnEnd() error {
	at := j.now().UTC()
	return j.append(turnRecord{Type: recordTurn, T: at, State: turnEnd}, at)
}

func (j *Journal) SetName(title string) error {
	at := j.now().UTC()
	return j.append(nameRecord{Type: recordName, T: at, Title: truncateTitle(title)}, at)
}

func (j *Journal) Close(clean bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return j.err
	}
	j.closed = true
	if clean && j.err == nil {
		at := j.now().UTC()
		j.err = j.writeRecord(closeRecord{Type: recordClose, T: at}, at)
	}
	j.err = errors.Join(j.err, j.close())
	return j.err
}

func (j *Journal) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *Journal) Path() string {
	return j.path
}

func (j *Journal) ID() string {
	return j.header.ID
}

func (j *Journal) append(record any, at time.Time) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.err != nil {
		return j.err
	}
	j.err = j.writeRecord(record, at)
	return j.err
}

func (j *Journal) writeRecord(record any, at time.Time) error {
	line, err := encode(record)
	if err != nil {
		return err
	}
	var meta []byte
	if renamed, ok := record.(nameRecord); ok {
		j.header.Title = renamed.Title
		if meta, err = json.Marshal(j.header); err != nil {
			return err
		}
	}
	return j.write(line, meta, at)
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
	unlock, err := fileio.TryLock(path + lockSuffix)
	if err != nil {
		if errors.Is(err, fileio.ErrLocked) {
			return nil, ErrInUse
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

func parseLog(data []byte) (Log, int) {
	var log Log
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
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil {
			break
		}
		applyRecord(&log, envelope.Type, line)
		offset = next
	}
	return log, offset
}

func applyRecord(log *Log, kind string, line []byte) {
	if kind != recordClose {
		log.Clean = false
	}
	switch kind {
	case recordHeader:
		var record headerRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return
		}
		log.Header = Header{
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
