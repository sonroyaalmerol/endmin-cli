package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// WithRunStore keeps every run, its events and where its session stands,
// under <agentDir>/runs, so runs outlive the process: RestoreLive starts
// again the runs that were going on when it ended, and Restore any run kept.
func WithRunStore() Option {
	return func(o *options) { o.runStore = true }
}

// StoredRun is a run kept on disk.
type StoredRun struct {
	ID      string    `json:"id"`
	Info    RunInfo   `json:"info"`
	Title   string    `json:"title,omitempty"`
	Updated time.Time `json:"updated"`
	// Live says the run was going on when it was kept last, as it is after
	// the process that ran it ended.
	Live bool `json:"live,omitempty"`
}

// runMeta is where a kept run stands.
type runMeta struct {
	ID         string     `json:"id"`
	Info       RunInfo    `json:"info"`
	Title      string     `json:"title,omitempty"`
	Model      string     `json:"model,omitempty"`
	Effort     string     `json:"effort,omitempty"`
	Pin        string     `json:"pin,omitempty"`
	Checkpoint Checkpoint `json:"checkpoint"`
	Busy       bool       `json:"busy,omitempty"`
	Live       bool       `json:"live,omitempty"`
	Updated    time.Time  `json:"updated"`
}

const (
	runsDir    = "runs"
	eventsFile = "events.cbor"
	metaFile   = "meta.cbor"
	// flushEvery is how often a run's new events and state go to disk.
	flushEvery = 250 * time.Millisecond
)

var errNoRunStore = fmt.Errorf("%w: runs are not kept; see WithRunStore", ErrNotFound)

func (c *Core) runsRoot() string { return filepath.Join(c.opts.agentDir, runsDir) }

func (c *Core) runDir(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", fmt.Errorf("%w: run %q", ErrNotFound, id)
	}
	return filepath.Join(c.runsRoot(), id), nil
}

// runLog writes a run to disk as it goes.
type runLog struct {
	dir string
	pin string
	// mu orders the flushes; file and meta are its.
	mu   sync.Mutex
	file *os.File
	// pending are the events published since the last flush; the run's
	// histMu guards them.
	pending []Event
	meta    []byte
	live    bool
	stop    chan struct{}
}

// keep starts writing run to disk: its events from now on, and where it
// stands whenever that changes.
func (r *Run) keep(pin string) error {
	dir, err := r.core.runDir(r.id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, eventsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	log := &runLog{dir: dir, file: file, pin: pin, live: true, stop: make(chan struct{})}
	r.metaDirty.Store(true)
	r.histMu.Lock()
	// What happened before the run was kept goes first.
	log.pending = r.unkept
	r.unkept = nil
	r.log = log
	r.histMu.Unlock()
	r.wg.Go(func() { r.flushing(log) })
	return nil
}

func (r *Run) flushing(log *runLog) {
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := r.flush(log, true); err != nil {
				r.core.opts.logger.Warn("core: keep a run", "run", r.id, "error", err)
			}
		case <-log.stop:
			return
		}
	}
}

// flush writes the events published since the last flush, and where the run
// stands when that changed. live says the run goes on.
func (r *Run) flush(log *runLog, live bool) error {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.file == nil {
		return nil
	}
	r.histMu.Lock()
	events := log.pending
	log.pending = nil
	r.histMu.Unlock()
	if len(events) == 0 && !r.metaDirty.Load() && log.live == live {
		return nil
	}
	var buf []byte
	for _, event := range events {
		data, err := cbor.Marshal(event)
		if err != nil {
			r.core.opts.logger.Warn("core: keep an event", "run", r.id, "type", event.Type, "error", err)
			continue
		}
		buf = append(buf, data...)
	}
	if len(buf) > 0 {
		if _, err := log.file.Write(buf); err != nil {
			return err
		}
	}
	log.live = live
	r.metaDirty.Store(false)
	if err := r.saveMeta(log, live); err != nil {
		r.metaDirty.Store(true)
		return err
	}
	return nil
}

func (r *Run) saveMeta(log *runLog, live bool) error {
	meta := runMeta{ID: r.id, Info: r.info, Title: r.Title(), Pin: log.pin, Live: live}
	if r.host != nil {
		state := r.host.State()
		meta.Model, meta.Effort = state.Model, state.Effort
		meta.Checkpoint = r.Checkpoint()
		meta.Busy = r.Activity().Busy
	}
	data, err := cbor.Marshal(meta)
	if err != nil {
		return err
	}
	if bytes.Equal(data, log.meta) {
		return nil
	}
	meta.Updated = time.Now()
	stamped, err := cbor.Marshal(meta)
	if err != nil {
		return err
	}
	if err := fileio.WriteAtomic(filepath.Join(log.dir, metaFile), stamped, 0o600); err != nil {
		return err
	}
	log.meta = data
	return nil
}

// unkeep ends writing run to disk; live says it goes on in a later process.
func (r *Run) unkeep(live bool) error {
	r.histMu.Lock()
	log := r.log
	r.histMu.Unlock()
	if log == nil {
		return nil
	}
	close(log.stop)
	err := r.flush(log, live)
	log.mu.Lock()
	defer log.mu.Unlock()
	file := log.file
	log.file = nil
	return errors.Join(err, file.Close())
}

// Title is what the user named the run; empty until they do.
func (r *Run) Title() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.title
}

// SetTitle names the run.
func (r *Run) SetTitle(title string) {
	title = strings.TrimSpace(title)
	r.mu.Lock()
	changed := r.title != title
	r.title = title
	r.mu.Unlock()
	if changed {
		r.metaDirty.Store(true)
	}
}

// LastActive is when the run last worked or heard from the user. What a run
// publishes when it is restored, such as its session starting again, does not
// count: a run left idle stays idle across restarts of the daemon.
func (r *Run) LastActive() time.Time {
	r.histMu.Lock()
	defer r.histMu.Unlock()
	if !r.lastActive.IsZero() {
		return r.lastActive
	}
	return r.info.Started
}

func readMeta(dir string) (runMeta, error) {
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return runMeta{}, err
	}
	var meta runMeta
	if err := cbor.Unmarshal(data, &meta); err != nil {
		return runMeta{}, fmt.Errorf("%s: %w", dir, err)
	}
	return meta, nil
}

// storedEvent is an Event as kept, its data still encoded.
type storedEvent struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      cbor.Raw  `json:"data,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
}

type historyRead struct {
	events     []Event
	seq        uint64
	lastActive time.Time
}

func readEvents(dir string) (historyRead, error) {
	file, err := os.Open(filepath.Join(dir, eventsFile))
	if errors.Is(err, os.ErrNotExist) {
		return historyRead{}, nil
	}
	if err != nil {
		return historyRead{}, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			return
		}
	}()
	dec := cbor.NewDecoder(bufio.NewReader(file))
	var out historyRead
	totalBytes := 0
	for {
		var kept storedEvent
		if err := dec.Decode(&kept); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				// A write the process did not finish is left out.
				return out, nil
			}
			return out, err
		}
		event := Event{RunID: kept.RunID, Type: kept.Type, SessionID: kept.SessionID, Time: kept.Time, Seq: kept.Seq}
		if len(kept.Data) > 0 {
			event.Data = kept.Data
		}
		if event.Seq > out.seq {
			out.seq = event.Seq
		}
		if startsActivity(event.Type) {
			out.lastActive = event.Time
		}
		out.events = append(out.events, event)
		totalBytes += eventBytes(event)
		out.events = trimEvents(out.events, &totalBytes)
	}
}

// StoredRuns are the runs kept on disk, the latest first.
func (c *Core) StoredRuns() ([]StoredRun, error) {
	if !c.opts.runStore {
		return nil, nil
	}
	entries, err := os.ReadDir(c.runsRoot())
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
		meta, err := readMeta(filepath.Join(c.runsRoot(), entry.Name()))
		if err != nil {
			continue
		}
		out = append(out, StoredRun{ID: meta.ID, Info: meta.Info, Title: meta.Title, Updated: meta.Updated, Live: meta.Live})
	}
	slices.SortFunc(out, func(a, b StoredRun) int { return b.Updated.Compare(a.Updated) })
	return out, nil
}

// Restore starts a kept run again where it stood, under its own id, with
// every event it published. A run going on already is returned as it is.
func (c *Core) Restore(ctx context.Context, id string) (*Run, error) {
	if !c.opts.runStore {
		return nil, errNoRunStore
	}
	// One restore at a time, so two asking for one run start it once.
	c.restoreMu.Lock()
	defer c.restoreMu.Unlock()
	if run, err := c.Run(id); err == nil {
		return run, nil
	}
	dir, err := c.runDir(id)
	if err != nil {
		return nil, err
	}
	meta, err := readMeta(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	history, err := readEvents(dir)
	if err != nil {
		return nil, err
	}
	cp := meta.Checkpoint
	task := Task{
		Cwd:          meta.Info.Cwd,
		AddDirs:      meta.Info.AddDirs,
		Model:        meta.Model,
		Pin:          meta.Pin,
		Effort:       meta.Effort,
		WorkflowType: cp.WorkflowType,
		Interactive:  true,
		Resume: &Resume{
			SessionID:    cp.SessionID,
			Entries:      cp.Entries,
			Interrupted:  meta.Busy,
			WorkflowType: cp.WorkflowType,
		},
	}
	return c.startRun(ctx, task, &restoring{meta: meta, history: history})
}

// RestoreLive restores every kept run that was going on when the process
// that ran it ended. A run that cannot be restored is left kept.
func (c *Core) RestoreLive(ctx context.Context) ([]*Run, error) {
	stored, err := c.StoredRuns()
	if err != nil {
		return nil, err
	}
	var runs []*Run
	var errs error
	for _, kept := range stored {
		if !kept.Live {
			continue
		}
		run, err := c.Restore(ctx, kept.ID)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("run %s: %w", kept.ID, err))
			continue
		}
		runs = append(runs, run)
	}
	return runs, errs
}

// ForgetRun removes a kept run that is not going on.
func (c *Core) ForgetRun(id string) error {
	if _, err := c.Run(id); err == nil {
		return fmt.Errorf("run %s is going on; close it first", id)
	}
	dir, err := c.runDir(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// restoring is a kept run being started again.
type restoring struct {
	meta    runMeta
	history historyRead
}

// seed gives a restored run what it published before.
func (r *Run) seed(history historyRead) {
	r.histMu.Lock()
	defer r.histMu.Unlock()
	if history.seq > r.seq {
		r.seq = history.seq
	}
	for _, event := range history.events {
		r.record(event)
	}
	if !history.lastActive.IsZero() {
		r.lastActive = history.lastActive
	}
}

// tidyKeptRuns removes the kept runs not going on whose last change is
// older than keep; zero keeps them for ever.
func (c *Core) tidyKeptRuns(now time.Time, keep time.Duration) (int, error) {
	if !c.opts.runStore || keep <= 0 {
		return 0, nil
	}
	stored, err := c.StoredRuns()
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs error
	for _, kept := range stored {
		if kept.Live || now.Sub(kept.Updated) < keep {
			continue
		}
		if _, err := c.Run(kept.ID); err == nil {
			continue
		}
		if err := c.ForgetRun(kept.ID); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		removed++
	}
	return removed, errs
}

// textOf is the text of a streamed chunk kept on disk.
func textOf(data any) (acp.ContentBlock, bool) {
	switch value := data.(type) {
	case agent.TextChunk:
		return value.Content, true
	case cbor.Raw:
		var chunk agent.TextChunk
		if cbor.Unmarshal(value, &chunk) != nil {
			return acp.ContentBlock{}, false
		}
		return chunk.Content, true
	}
	return acp.ContentBlock{}, false
}
