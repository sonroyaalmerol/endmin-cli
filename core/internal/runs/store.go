package runs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

const (
	runsDir    = "runs"
	eventsFile = "events.cbor"
	MetaFile   = "meta.cbor"
	FlushEvery = 250 * time.Millisecond
)

type StoredRun struct {
	ID      string    `json:"id"`
	Info    RunInfo   `json:"info"`
	Title   string    `json:"title,omitempty"`
	Updated time.Time `json:"updated"`
	Live    bool      `json:"live,omitempty"`
}

type Entry struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type Resume struct {
	SessionID    string  `json:"sessionId"`
	Entries      []Entry `json:"entries"`
	Interrupted  bool    `json:"interrupted"`
	WorkflowType string  `json:"workflowType,omitempty"`
	// Jobs are the tools that ran in the background when the daemon stopped.
	Jobs []string `json:"jobs,omitempty"`
}

type Checkpoint struct {
	SessionID     string  `json:"sessionId"`
	WorkflowRunID string  `json:"workflowRunId,omitempty"`
	Stage         int     `json:"stage"`
	Live          bool    `json:"live"`
	Model         string  `json:"model,omitempty"`
	Effort        string  `json:"effort,omitempty"`
	Entries       []Entry `json:"entries,omitempty"`
	WorkflowType  string  `json:"workflowType,omitempty"`
}

type Meta struct {
	ID         string     `json:"id"`
	Info       RunInfo    `json:"info"`
	Title      string     `json:"title,omitempty"`
	Model      string     `json:"model,omitempty"`
	Effort     string     `json:"effort,omitempty"`
	Pin        string     `json:"pin,omitempty"`
	Checkpoint Checkpoint `json:"checkpoint"`
	Busy       bool       `json:"busy,omitempty"`
	Jobs       []string   `json:"jobs,omitempty"`
	// Away is the risk limit of /afk while the user is away, so a restart
	// keeps answering for them.
	Away    string    `json:"away,omitempty"`
	Live    bool      `json:"live,omitempty"`
	Updated time.Time `json:"updated"`
}

type RunLog struct {
	dir    string
	id     string
	logger *slog.Logger
	mu     sync.Mutex
	file   *os.File
	// size is how much of the file holds flushed events.
	size     int64
	meta     []byte
	metaFn   func() Meta
	live     bool
	stop     chan struct{}
	stopOnce sync.Once
}

type HistoryRead struct {
	Dir        string
	Size       int64
	Seq        uint64
	LastActive time.Time
}

type storedEvent struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      cbor.Raw  `json:"data,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
}

func runsRoot(agentDir string) string {
	return filepath.Join(agentDir, runsDir)
}

func RunDir(agentDir, id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", fmt.Errorf("invalid run id %q", id)
	}
	return filepath.Join(runsRoot(agentDir), id), nil
}

func OpenLog(agentDir, id string, logger *slog.Logger) (*RunLog, error) {
	dir, err := RunDir(agentDir, id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return OpenLogAt(dir, id, logger)
}

// unpackEvents makes the events of a run that was idle for long readable.
func unpackEvents(dir string) error {
	plain := filepath.Join(dir, eventsFile)
	if _, err := os.Stat(plain); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := storage.Unpack(plain + storage.Suffix)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func OpenLogAt(dir, id string, logger *slog.Logger) (*RunLog, error) {
	if err := unpackEvents(dir); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, eventsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &RunLog{dir: dir, id: id, logger: logger, file: file, size: info.Size(), live: true, stop: make(chan struct{})}, nil
}

func (l *RunLog) Dir() string {
	return l.dir
}

func (l *RunLog) Stopped() <-chan struct{} {
	return l.stop
}

func (l *RunLog) SetMeta(meta func() Meta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.metaFn = meta
}

func (l *RunLog) Flush(h *History, live bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	events, dirty := h.takePending(l)
	if len(events) == 0 && !dirty && l.live == live {
		return nil
	}
	var buf []byte
	for _, event := range events {
		data, err := cbor.Marshal(event)
		if err != nil {
			if l.logger != nil {
				l.logger.Warn("core: keep an event", "run", l.id, "type", event.Type, "error", err)
			}
			continue
		}
		buf = append(buf, data...)
	}
	if len(buf) > 0 {
		n, err := l.file.Write(buf)
		l.size += int64(n)
		if err != nil {
			return err
		}
	}
	l.live = live
	h.clearMetaDirty()
	if err := l.saveMeta(live); err != nil {
		h.MarkMetaDirty()
		return err
	}
	return nil
}

func (l *RunLog) Close(h *History, live bool) error {
	l.stopOnce.Do(func() { close(l.stop) })
	err := l.Flush(h, live)
	l.mu.Lock()
	defer l.mu.Unlock()
	file := l.file
	l.file = nil
	if file == nil {
		return err
	}
	return errors.Join(err, file.Close())
}

func (l *RunLog) saveMeta(live bool) error {
	var m Meta
	if l.metaFn != nil {
		m = l.metaFn()
	}
	m.ID = l.id
	m.Live = live
	data, err := cbor.Marshal(m)
	if err != nil {
		return err
	}
	if bytes.Equal(data, l.meta) {
		return nil
	}
	m.Updated = time.Now()
	stamped, err := cbor.Marshal(m)
	if err != nil {
		return err
	}
	if err := fileio.WriteAtomic(filepath.Join(l.dir, MetaFile), stamped, 0o600); err != nil {
		return err
	}
	l.meta = data
	return nil
}

func ReadMeta(dir string) (Meta, error) {
	data, err := os.ReadFile(filepath.Join(dir, MetaFile))
	if err != nil {
		return Meta{}, err
	}
	var meta Meta
	if err := cbor.Unmarshal(data, &meta); err != nil {
		return Meta{}, fmt.Errorf("%s: %w", dir, err)
	}
	return meta, nil
}

func ReadEvents(dir string) (HistoryRead, error) {
	return ReadEventsWith(dir, nil)
}

// ReadEventsWith reads what a run kept, handing each event to observe.
func ReadEventsWith(dir string, observe func(Event)) (HistoryRead, error) {
	out := HistoryRead{Dir: dir}
	if err := unpackEvents(dir); err != nil {
		return out, err
	}
	if info, err := os.Stat(filepath.Join(dir, eventsFile)); err == nil {
		out.Size = info.Size()
	}
	err := readEvents(dir, out.Size, func(event Event) {
		out.Seq = max(out.Seq, event.Seq)
		if startsActivity(event.Type) {
			out.LastActive = event.Time
		}
		if observe != nil {
			observe(event)
		}
	})
	return out, err
}

func ReadEventsReadOnly(dir string, observe func(Event)) error {
	return readEventsReadOnly(filepath.Join(dir, eventsFile), os.Open, observe)
}

func readEventsReadOnly(plain string, open func(string) (*os.File, error), observe func(Event)) (err error) {
	file, err := open(plain)
	if err == nil {
		defer func() { err = errors.Join(err, file.Close()) }()
		return decodeEvents(file, observe)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	packed, err := storage.Open(plain + storage.Suffix)
	if errors.Is(err, os.ErrNotExist) {
		var retry *os.File
		retry, err = open(plain)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, retry.Close()) }()
		return decodeEvents(retry, observe)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, packed.Close()) }()
	return decodeEvents(packed, observe)
}

// readEvents decodes the first size bytes of a run's events. A torn last
// event, cut by a crash mid-write, ends them.
func readEvents(dir string, size int64, each func(Event)) (err error) {
	file, err := os.Open(filepath.Join(dir, eventsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return decodeEvents(io.LimitReader(file, size), each)
}

func decodeEvents(r io.Reader, each func(Event)) error {
	dec := cbor.NewDecoder(bufio.NewReader(r))
	for {
		var kept storedEvent
		if err := dec.Decode(&kept); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		event := Event{RunID: kept.RunID, Type: kept.Type, SessionID: kept.SessionID, Time: kept.Time, Seq: kept.Seq}
		if len(kept.Data) > 0 {
			event.Data = kept.Data
		}
		each(event)
	}
}

func StoredRuns(agentDir string) ([]StoredRun, error) {
	root := runsRoot(agentDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]StoredRun, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		meta, err := ReadMeta(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		out = append(out, StoredRun{ID: meta.ID, Info: meta.Info, Title: meta.Title, Updated: meta.Updated, Live: meta.Live})
	}
	slices.SortFunc(out, func(a, b StoredRun) int { return b.Updated.Compare(a.Updated) })
	return out, nil
}

func packEvents(agentDir, id string) error {
	dir, err := RunDir(agentDir, id)
	if err != nil {
		return err
	}
	_, err = storage.Compress(filepath.Join(dir, eventsFile), nil)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, storage.ErrChanged) {
		return nil
	}
	return err
}

func ForgetRun(agentDir, id string) error {
	dir, err := RunDir(agentDir, id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// packAfter is how long a run is idle before its events are compressed.
const packAfter = 24 * time.Hour

// Rotatable are the kept runs that are not running.
func Rotatable(agentDir string, running func(id string) bool) ([]storage.Kept, error) {
	stored, err := StoredRuns(agentDir)
	if err != nil {
		return nil, err
	}
	var out []storage.Kept
	for _, kept := range stored {
		if kept.Live || running != nil && running(kept.ID) {
			continue
		}
		dir, err := RunDir(agentDir, kept.ID)
		if err != nil {
			return nil, err
		}
		size, err := storage.DirSize(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, storage.Kept{At: kept.Updated, Bytes: size, Remove: func() error {
			if running != nil && running(kept.ID) {
				return storage.ErrInUse
			}
			return ForgetRun(agentDir, kept.ID)
		}})
	}
	return out, nil
}

// TidyKeptRuns removes the runs idle for longer than keep, unless it is zero,
// and compresses the events of the others.
func TidyKeptRuns(agentDir string, now time.Time, keep time.Duration, running func(id string) bool) (int, error) {
	stored, err := StoredRuns(agentDir)
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs error
	for _, kept := range stored {
		idle := now.Sub(kept.Updated)
		old := keep > 0 && idle >= keep
		// One marked live that is not running could not be restored.
		if kept.Live && !old || idle < packAfter && !old || running != nil && running(kept.ID) {
			continue
		}
		if !old {
			errs = errors.Join(errs, packEvents(agentDir, kept.ID))
			continue
		}
		if err := ForgetRun(agentDir, kept.ID); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		removed++
	}
	return removed, errs
}
