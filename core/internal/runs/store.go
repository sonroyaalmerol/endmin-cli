package runs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
)

const (
	family     = "runs"
	FlushEvery = 250 * time.Millisecond

	encodedKept = 64 << 10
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
	agentDir string
	id       string
	logger   *slog.Logger
	mu       sync.Mutex
	streams  *stream.Log
	size     int64
	meta     []byte
	encoded  bytes.Buffer
	metaFn   func() Meta
	live     bool
	stop     chan struct{}
	stopOnce sync.Once
}

type HistoryRead struct {
	AgentDir   string
	ID         string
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

func ValidID(id string) error {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return fmt.Errorf("invalid run id %q", id)
	}
	return nil
}

func streamID(id string) stream.ID {
	return stream.ID{Family: family, Key: id}
}

func OpenLog(agentDir, id string, logger *slog.Logger) (*RunLog, error) {
	if err := ValidID(id); err != nil {
		return nil, err
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		return nil, err
	}
	size, err := streams.Size(streamID(id))
	if err != nil {
		return nil, errors.Join(err, streams.Close())
	}
	return &RunLog{agentDir: agentDir, id: id, logger: logger, streams: streams, size: size, live: true, stop: make(chan struct{})}, nil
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
	if l.streams == nil {
		return nil
	}
	events, dirty := h.takePending(l)
	if len(events) == 0 && !dirty && l.live == live {
		return nil
	}
	l.encode(events)
	l.live = live
	h.clearMetaDirty()
	err := l.save(l.encoded.Bytes(), live)
	if l.encoded.Cap() > encodedKept {
		l.encoded = bytes.Buffer{}
	}
	if err != nil {
		h.requeue(l, events)
		return err
	}
	return nil
}

func (l *RunLog) encode(events []Event) {
	l.encoded.Reset()
	for _, event := range events {
		whole := l.encoded.Len()
		if err := cbor.MarshalToBuffer(event, &l.encoded); err != nil {
			l.encoded.Truncate(whole)
			if l.logger != nil {
				l.logger.Warn("core: keep an event", "run", l.id, "type", event.Type, "error", err)
			}
		}
	}
}

func (l *RunLog) Close(h *History, live bool) error {
	l.stopOnce.Do(func() { close(l.stop) })
	err := l.Flush(h, live)
	l.mu.Lock()
	defer l.mu.Unlock()
	streams := l.streams
	l.streams = nil
	if streams == nil {
		return err
	}
	return errors.Join(err, streams.Close())
}

func (l *RunLog) save(events []byte, live bool) error {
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
	var stamped []byte
	if !bytes.Equal(data, l.meta) {
		m.Updated = time.Now()
		if stamped, err = cbor.Marshal(m); err != nil {
			return err
		}
	}
	if len(events) == 0 && stamped == nil {
		return nil
	}
	size := l.size
	if err := l.streams.Update(func(w stream.Writer) (err error) {
		if len(events) > 0 {
			if size, err = w.Append(streamID(l.id), events, time.Now()); err != nil {
				return err
			}
		}
		if stamped == nil {
			return nil
		}
		return w.SetMeta(streamID(l.id), stamped)
	}); err != nil {
		return err
	}
	l.size, l.meta = size, data
	return nil
}

func ReadMeta(agentDir, id string) (Meta, error) {
	return readMeta(stream.Open, agentDir, id)
}

func ReadMetaReadOnly(agentDir, id string) (Meta, error) {
	return readMeta(stream.OpenReadOnly, agentDir, id)
}

type opener func(agentDir string) (*stream.Log, error)

func readMeta(open opener, agentDir, id string) (_ Meta, err error) {
	if err := ValidID(id); err != nil {
		return Meta{}, err
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		return Meta{}, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	data, err := streams.Meta(streamID(id))
	if err != nil {
		return Meta{}, err
	}
	var meta Meta
	if err := cbor.Unmarshal(data, &meta); err != nil {
		return Meta{}, fmt.Errorf("run %s: %w", id, err)
	}
	return meta, nil
}

func ReadEvents(agentDir, id string) (HistoryRead, error) {
	return ReadEventsWith(agentDir, id, nil)
}

// ReadEventsWith reads what a run kept, handing each event to observe.
func ReadEventsWith(agentDir, id string, observe func(Event)) (_ HistoryRead, err error) {
	out := HistoryRead{AgentDir: agentDir, ID: id}
	streams, err := stream.Open(agentDir)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	if out.Size, err = streams.Size(streamID(id)); err != nil {
		return out, err
	}
	err = readEvents(streams, id, out.Size, func(event Event) {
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

func ReadEventsReadOnly(agentDir, id string, observe func(Event)) (err error) {
	streams, err := stream.OpenReadOnly(agentDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	size, err := streams.Size(streamID(id))
	if err != nil {
		return err
	}
	return readEvents(streams, id, size, observe)
}

func readEvents(streams *stream.Log, id string, size int64, each func(Event)) error {
	content, err := streams.Reader(streamID(id), size)
	if err != nil {
		return err
	}
	return decodeEvents(content, each)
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
	return storedRuns(stream.Open, agentDir)
}

func StoredRunsReadOnly(agentDir string) ([]StoredRun, error) {
	out, err := storedRuns(stream.OpenReadOnly, agentDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

func storedRuns(open opener, agentDir string) (_ []StoredRun, err error) {
	streams, err := stream.Open(agentDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	entries, err := streams.List(family)
	if err != nil {
		return nil, err
	}
	out := make([]StoredRun, 0, len(entries))
	for _, entry := range entries {
		if run, ok := storedRun(entry); ok {
			out = append(out, run)
		}
	}
	slices.SortFunc(out, func(a, b StoredRun) int { return b.Updated.Compare(a.Updated) })
	return out, nil
}

func storedRun(entry stream.Entry) (StoredRun, bool) {
	var meta Meta
	if cbor.Unmarshal(entry.Meta, &meta) != nil {
		return StoredRun{}, false
	}
	return StoredRun{ID: meta.ID, Info: meta.Info, Title: meta.Title, Updated: meta.Updated, Live: meta.Live}, true
}

func ForgetRun(agentDir, id string) (err error) {
	if err := ValidID(id); err != nil {
		return err
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	return streams.Delete(streamID(id))
}

// packAfter is how long a run is idle before its events are compressed.
const packAfter = 24 * time.Hour

// Rotatable are the kept runs that are not running.
func Rotatable(agentDir string, running func(id string) bool) (_ []storage.Kept, err error) {
	streams, err := stream.Open(agentDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	entries, err := streams.List(family)
	if err != nil {
		return nil, err
	}
	var out []storage.Kept
	for _, entry := range entries {
		kept, ok := storedRun(entry)
		if !ok || kept.Live || running != nil && running(kept.ID) {
			continue
		}
		out = append(out, storage.Kept{At: kept.Updated, Bytes: entry.Size + int64(len(entry.Meta)), Remove: func() error {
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
func TidyKeptRuns(agentDir string, now time.Time, keep time.Duration, running func(id string) bool) (removed int, err error) {
	stored, err := StoredRuns(agentDir)
	if err != nil {
		return 0, err
	}
	streams, err := stream.Open(agentDir)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	var errs error
	for _, kept := range stored {
		idle := now.Sub(kept.Updated)
		old := keep > 0 && idle >= keep
		// One marked live that is not running could not be restored.
		if kept.Live && !old || idle < packAfter && !old || running != nil && running(kept.ID) {
			continue
		}
		if !old {
			_, err := streams.Compact(streamID(kept.ID))
			errs = errors.Join(errs, err)
			continue
		}
		if err := streams.Delete(streamID(kept.ID)); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		removed++
	}
	return removed, errs
}
