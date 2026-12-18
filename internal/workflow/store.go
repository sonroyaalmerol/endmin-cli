package workflow

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	runIDChars   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	storeDBName  = "workflow-store.db"
	locksDirName = "workflow-locks"
)

var recoveryNoteRe = regexp.MustCompile(`^recovery-\d+\.md$`)

type Store struct {
	AgentDir string
	FS       *VFS

	db      *base.DB
	dbPath  string
	openErr error
	// states keeps decoded run states while the database file is unchanged:
	// every tool call reads the run's state.
	states *stateCache
}

// metricsBucket keeps each metrics envelope under its own key, run id first,
// so an append writes one record instead of the whole history again.
const metricsBucket = "metrics"

// historyBucket keeps the envelopes of every run and session by time alone.
const historyBucket = "metrics_history"

var metricSeq atomic.Uint32

// maxCachedStates bounds the run states kept decoded.
const maxCachedStates = 64

type runState struct {
	file  os.FileInfo
	state State
	// missing says the run has no state.
	missing bool
}

type stateCache struct {
	mu   sync.Mutex
	runs map[string]runState
}

// get is the run's state if it was decoded from the file as it is now, or
// fs.ErrNotExist when there was none.
func (c *stateCache) get(id string, file os.FileInfo) (State, error, bool) {
	c.mu.Lock()
	cached, ok := c.runs[id]
	c.mu.Unlock()
	if !ok || !os.SameFile(file, cached.file) || file.Size() != cached.file.Size() || !file.ModTime().Equal(cached.file.ModTime()) {
		return State{}, nil, false
	}
	if cached.missing {
		return State{}, fs.ErrNotExist, true
	}
	return cached.state.clone(), nil, true
}

func (c *stateCache) put(id string, file os.FileInfo, state State, missing bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.runs) >= maxCachedStates {
		clear(c.runs)
	}
	c.runs[id] = runState{file: file, state: state.clone(), missing: missing}
}

// clone is st with nothing shared with it.
func (st State) clone() State {
	if st.Jump != nil {
		jump := *st.Jump
		st.Jump = &jump
	}
	st.FastTouched = slices.Clone(st.FastTouched)
	return st
}

// New opens the run store like Open, but keeps the error inside the returned
// store instead of failing, so a session can start and report it later.
func New(agentDir string, contracts fs.FS) Store {
	store, err := Open(agentDir, contracts)
	if err != nil {
		abs, absErr := filepath.Abs(agentDir)
		if absErr != nil {
			abs = agentDir
		}
		return Store{AgentDir: abs, openErr: err}
	}
	return store
}

// Open opens the run store under agentDir. contracts is the workflow type's
// contract tree (see ContractFS): the store serves its stage contracts
// read-only and copies its worker briefs in when they are missing. A nil tree
// opens the store for inspection only.
func Open(agentDir string, contracts fs.FS) (Store, error) {
	abs, err := filepath.Abs(agentDir)
	if err != nil {
		return Store{}, err
	}
	dbPath := filepath.Join(abs, storeDBName)
	db, err := acquireDB(dbPath)
	if err != nil {
		return Store{}, err
	}
	fsys, err := NewVFS(db, filepath.Join(abs, "workflows", "workflow"), contracts, nil)
	if err != nil {
		return Store{}, errors.Join(err, releaseDB(dbPath))
	}
	store := Store{AgentDir: abs, FS: fsys, db: db, dbPath: dbPath, states: &stateCache{runs: map[string]runState{}}}
	if err := store.seed(contracts); err != nil {
		return Store{}, errors.Join(err, store.Close())
	}
	return store, nil
}

func (s Store) Close() error {
	if s.dbPath == "" {
		return s.openErr
	}
	return releaseDB(s.dbPath)
}

func (s Store) DB() *base.DB {
	return s.db
}

func (s Store) Workspace() string {
	return filepath.Join(s.AgentDir, "workflows", "workflow")
}

func (s Store) RunsDir() string {
	return filepath.Join(s.Workspace(), "runs")
}

func (s Store) RunDir(id string) string {
	return filepath.Join(s.RunsDir(), id)
}

func (s Store) ContractPath(stage int) string {
	return filepath.Join(s.Workspace(), "stages", Stages[stage].Folder, "CONTEXT.md")
}

func (s Store) StageOutput(id string, stage int) string {
	return filepath.Join(s.RunDir(id), Stages[stage].Folder, "output")
}

func (s Store) ArtifactPath(id string, stage int) string {
	return filepath.Join(s.StageOutput(id, stage), Stages[stage].Artifact)
}

func (s Store) ReadFile(path string) ([]byte, error) {
	if s.FS != nil && s.FS.Contains(path) {
		return s.FS.ReadFile(path)
	}
	if s.FS == nil && s.inWorkspace(path) {
		return nil, s.ready()
	}
	return os.ReadFile(path)
}

func (s Store) WriteFile(path string, data []byte, perm fs.FileMode) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return ErrVFSOutside
	}
	return s.FS.WriteFile(path, data, perm)
}

func (s Store) AppendFile(path string, data []byte, perm fs.FileMode) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return ErrVFSOutside
	}
	return s.FS.AppendFile(path, data, perm)
}

// AppendMetric stores one metrics envelope: under its run, when it has one,
// for the run's own view, and in the history every project shares, which
// outlives the run until storage.keep_metrics drops it.
func (s Store) AppendMetric(runID string, record metrics.Envelope) error {
	inRun := ValidRunID(runID)
	if runID != "" && !inRun {
		return fmt.Errorf("invalid run id %q", runID)
	}
	if err := s.ready(); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	seq := metricSeq.Add(1)
	at := record.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	return s.db.Update(func(tx *base.Tx) error {
		if inRun {
			if err := tx.Put(metricsBucket, fmt.Sprintf("%s/%016x%08x", runID, uint64(time.Now().UnixNano()), seq), data); err != nil {
				return err
			}
		}
		return tx.Put(historyBucket, historyKey(at, seq), data)
	})
}

// historyKey sorts the history by time, so a read from a date and a prune
// before one look only at the keys on their side of it.
func historyKey(at time.Time, seq uint32) string {
	return fmt.Sprintf("%016x%08x", uint64(max(at.UnixNano(), 0)), seq)
}

// ReadMetricHistory returns every envelope of every project recorded at or
// after since, oldest first; a zero since reads them all.
func (s Store) ReadMetricHistory(since time.Time) ([]metrics.Envelope, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	from := historyKey(since, 0)
	var out []metrics.Envelope
	err := s.db.View(func(tx *base.Tx) error {
		return tx.Scan(historyBucket, "", func(key string, value []byte) error {
			if key < from || key == historyFilled {
				return nil
			}
			var envelope metrics.Envelope
			if json.Unmarshal(value, &envelope) != nil {
				return nil
			}
			out = append(out, envelope)
			return nil
		})
	})
	return out, err
}

// historyFilled marks the history as holding the runs' metrics stored before
// it existed; it sorts after every time key.
const historyFilled = "~filled"

// FillMetricHistory copies, once, the metrics runs stored before the history
// existed into it, so the insights start with them.
func (s Store) FillMetricHistory() (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	copied := 0
	err := s.db.Update(func(tx *base.Tx) error {
		if _, done := tx.Get(historyBucket, historyFilled); done {
			return nil
		}
		var seq uint32
		err := tx.Scan(metricsBucket, "", func(_ string, value []byte) error {
			var envelope metrics.Envelope
			if json.Unmarshal(value, &envelope) != nil {
				return nil
			}
			seq++
			copied++
			return tx.Put(historyBucket, historyKey(envelope.Timestamp, seq), value)
		})
		if err != nil {
			return err
		}
		return tx.Put(historyBucket, historyFilled, []byte("1"))
	})
	return copied, err
}

// PruneMetricHistory drops the history recorded before before.
func (s Store) PruneMetricHistory(before time.Time) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	until := historyKey(before, 0)
	removed := 0
	err := s.db.Update(func(tx *base.Tx) error {
		return tx.Scan(historyBucket, "", func(key string, _ []byte) error {
			if key >= until || key == historyFilled {
				return nil
			}
			removed++
			return tx.Delete(historyBucket, key)
		})
	})
	return removed, err
}

func (s Store) removeMetrics(runID string) error {
	return s.db.Update(func(tx *base.Tx) error {
		return tx.Scan(metricsBucket, runID+"/", func(key string, _ []byte) error {
			return tx.Delete(metricsBucket, key)
		})
	})
}

// ListRuns returns the ids of stored workflow runs in sorted order.
func (s Store) ListRuns() ([]string, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	entries, err := s.FS.Stored(s.RunsDir())
	if err != nil {
		return nil, err
	}
	// Stored keys are relative to the VFS root, so the prefix must be too.
	root, ok := s.FS.Rel(s.RunsDir())
	if !ok {
		return nil, nil
	}
	prefix := root + "/"
	seen := map[string]bool{}
	var out []string
	for _, entry := range entries {
		rel, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rel, "/")
		if !ValidRunID(id) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

// ReadMetrics returns a run's metrics envelopes in the order they were
// stored, including those of a metrics.jsonl kept by an older version.
func (s Store) ReadMetrics(runID string) ([]metrics.Envelope, error) {
	if !ValidRunID(runID) {
		return nil, fmt.Errorf("invalid run id %q", runID)
	}
	var out []metrics.Envelope
	data, err := s.ReadFile(filepath.Join(s.RunDir(runID), "metrics.jsonl"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var envelope metrics.Envelope
			if err := json.Unmarshal(line, &envelope); err != nil {
				return nil, err
			}
			out = append(out, envelope)
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
	}
	err = s.db.View(func(tx *base.Tx) error {
		return tx.Scan(metricsBucket, runID+"/", func(_ string, value []byte) error {
			var envelope metrics.Envelope
			if err := json.Unmarshal(value, &envelope); err != nil {
				return err
			}
			out = append(out, envelope)
			return nil
		})
	})
	return out, err
}

func (s Store) CreateExclusive(path string, data []byte, perm fs.FileMode) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return ErrVFSOutside
	}
	return s.FS.CreateExclusive(path, data, perm)
}

func (s Store) Remove(path string) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return ErrVFSOutside
	}
	if filepath.Dir(path) == s.RunsDir() && ValidRunID(filepath.Base(path)) {
		if err := s.removeMetrics(filepath.Base(path)); err != nil {
			return err
		}
	}
	return s.FS.Remove(path)
}

func (s Store) Stat(path string) (fs.FileInfo, error) {
	if s.FS != nil && s.FS.Contains(path) {
		return s.FS.Stat(path)
	}
	if s.FS == nil && s.inWorkspace(path) {
		return nil, s.ready()
	}
	return os.Stat(path)
}

func (s Store) ReadDir(path string) ([]fs.DirEntry, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if !s.FS.Contains(path) {
		return nil, ErrVFSOutside
	}
	return s.FS.ReadDir(path)
}

func (s Store) inWorkspace(path string) bool {
	rel, err := filepath.Rel(s.Workspace(), path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s Store) ready() error {
	if s.FS == nil {
		if s.openErr != nil {
			return s.openErr
		}
		return ErrVFSNoStore
	}
	return nil
}

type CreateRunOpts struct {
	Cwd     string
	Task    string
	Context string
	Stage   int
}

func (s Store) CreateRun(opts CreateRunOpts) (string, string, error) {
	id, root, err := s.createRunDir()
	if err != nil {
		return "", "", err
	}
	if err := s.writeFileMode(filepath.Join(root, "cwd.txt"), []byte(opts.Cwd), 0o600); err != nil {
		return "", "", err
	}
	if opts.Task != "" {
		if err := s.writeFileMode(filepath.Join(root, "task.md"), []byte(opts.Task+"\n"), 0o600); err != nil {
			return "", "", err
		}
		if opts.Stage > 0 {
			if !ValidStage(opts.Stage) {
				return "", "", fmt.Errorf("invalid stage %d", opts.Stage)
			}
			seed := opts.Context
			if strings.TrimSpace(seed) == "" {
				seed = opts.Task
			}
			inputPath := s.ArtifactPath(id, opts.Stage-1)
			if err := s.writeFileMode(inputPath, []byte(strings.TrimSpace(seed)+"\n"), 0o600); err != nil {
				return "", "", err
			}
		}
	}
	return id, root, nil
}

func (s Store) createRunDir() (string, string, error) {
	var raw [6]byte
	for range 256 {
		if _, err := rand.Read(raw[:]); err != nil {
			return "", "", err
		}
		var b [6]byte
		for i, v := range raw {
			b[i] = runIDChars[int(v)%len(runIDChars)]
		}
		id := "run-" + string(b[:])
		root := s.RunDir(id)
		err := s.CreateExclusive(filepath.Join(root, ".run"), nil, 0o600)
		if err == nil {
			return id, root, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", "", err
		}
	}
	return "", "", errors.New("could not allocate unique run directory")
}

type State struct {
	SessionID         string   `json:"sessionId"`
	Stage             int      `json:"stage"`
	Attempt           int      `json:"attempt,omitempty"`
	Revises           int      `json:"revises,omitempty"`
	ScoutCalls        int      `json:"scoutCalls,omitempty"`
	ScoutFailures     int      `json:"scoutFailures,omitempty"`
	ImplementCalls    int      `json:"implementCalls,omitempty"`
	ImplementFailures int      `json:"implementFailures,omitempty"`
	RefineCalls       int      `json:"refineCalls,omitempty"`
	VerifyReturns     int      `json:"verifyReturns,omitempty"`
	Completed         bool     `json:"completed,omitempty"`
	Paused            bool     `json:"paused,omitempty"`
	Recoveries        int      `json:"recoveries,omitempty"`
	Escalated         bool     `json:"escalated,omitempty"`
	Outcome           Outcome  `json:"outcome,omitempty"`
	Jump              *int     `json:"jump,omitempty"`
	Cancelled         bool     `json:"cancelled,omitempty"`
	Fast              bool     `json:"fast,omitempty"`
	FastTokens        int64    `json:"fastTokens,omitempty"`
	FastContext       int64    `json:"fastContext,omitempty"`
	PeakContext       int64    `json:"peakContext,omitempty"`
	FastWindow        int64    `json:"fastWindow,omitempty"`
	FastTurns         int      `json:"fastTurns,omitempty"`
	FastYellowTokens  int64    `json:"fastYellowTokens,omitempty"`
	FastRedTokens     int64    `json:"fastRedTokens,omitempty"`
	FastYellowTurns   int      `json:"fastYellowTurns,omitempty"`
	FastRedTurns      int      `json:"fastRedTurns,omitempty"`
	FastTuneSamples   int      `json:"fastTuneSamples,omitempty"`
	FastYellow        bool     `json:"fastYellow,omitempty"`
	FastWarned        bool     `json:"fastWarned,omitempty"`
	FastRedWarned     bool     `json:"fastRedWarned,omitempty"`
	FastReason        string   `json:"fastReason,omitempty"`
	FastTripped       bool     `json:"fastTripped,omitempty"`
	FastSent          bool     `json:"fastSent,omitempty"`
	FastTouched       []string `json:"fastTouched,omitempty"`
	NoFast            bool     `json:"noFast,omitempty"`
	NoImplementer     bool     `json:"noImplementer,omitempty"`
}

func (s Store) ReadState(id string) (State, error) {
	// The file is looked at before it is read: a write in between costs a
	// read more, never a stale state.
	var file os.FileInfo
	if s.states != nil {
		if info, err := os.Stat(s.dbPath); err == nil {
			if st, err, ok := s.states.get(id, info); ok {
				return st, err
			}
			file = info
		}
	}
	data, err := s.ReadFile(filepath.Join(s.RunDir(id), "state.json"))
	if err != nil {
		if file != nil && errors.Is(err, fs.ErrNotExist) {
			s.states.put(id, file, State{}, true)
		}
		return State{}, err
	}
	var st State
	if err := base.Unmarshal(data, &st); err != nil {
		return State{}, err
	}
	if file != nil {
		s.states.put(id, file, st, false)
	}
	return st, nil
}

func (s Store) SaveState(id string, next State) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return s.WriteFile(filepath.Join(s.RunDir(id), "state.json"), data, 0o600)
}

func (s Store) UpdateState(id string, patch func(*State)) (_ State, err error) {
	if _, err := s.ReadState(id); err != nil {
		return State{}, err
	}
	unlock, err := s.lock(id, "state")
	if err != nil {
		return State{}, err
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	cur, err := s.ReadState(id)
	if err != nil {
		return State{}, err
	}
	patch(&cur)
	if err := s.SaveState(id, cur); err != nil {
		return State{}, err
	}
	return cur, nil
}

func (s Store) AssertActive(marker spec.Marker, sessionID string) (State, error) {
	saved, err := s.ReadState(marker.ID)
	if err != nil {
		return State{}, err
	}
	if saved.Completed || saved.Stage != marker.Stage || saved.SessionID != sessionID {
		return State{}, ErrStageClosed
	}
	return saved, nil
}

func (s Store) lock(id, kind string) (func() error, error) {
	dir := filepath.Join(s.AgentDir, locksDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return base.LockFile(filepath.Join(dir, id+"."+kind+".lock"))
}

func (s Store) AcquireAdvanceLock(id string) (func() error, error) {
	dir := filepath.Join(s.AgentDir, locksDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return base.TryLockFile(filepath.Join(dir, id+".advance.lock"))
}

func (s Store) WriteNote(id, name, content string) (string, error) {
	target := filepath.Join(s.RunDir(id), name)
	if err := s.WriteFile(target, []byte(content), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

const redoNotePrefix = "redo-"

// RedoNote names the note that says why a stage is done again. Only that
// stage reads it, and it goes once the stage hands off.
func RedoNote(stage int) string {
	return redoNotePrefix + Stages[stage].Name + ".md"
}

// ClearRedo removes the redo note of a stage that has handed off.
func (s Store) ClearRedo(id string, stage int) error {
	err := s.Remove(filepath.Join(s.RunDir(id), RedoNote(stage)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s Store) AppendNote(id, name, content string) (string, error) {
	target := filepath.Join(s.RunDir(id), name)
	if err := s.AppendFile(target, []byte(content), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

func (s Store) CopyRecovery(id string, num int, srcPath string) (string, error) {
	data, err := s.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	return s.WriteNote(id, fmt.Sprintf("recovery-%d.md", num), string(data))
}

func (s Store) RecoveryPaths(id string) ([]string, error) {
	notes, err := s.stageNotes(id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range notes {
		if strings.HasPrefix(filepath.Base(p), "recovery-") {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s Store) stageNotes(id string) ([]string, error) {
	root := s.RunDir(id)
	entries, err := s.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if recoveryNoteRe.MatchString(name) || name == OverridesNote || name == "fast-stop.md" || strings.HasPrefix(name, redoNotePrefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = filepath.Join(root, name)
	}
	return out, nil
}

func (s Store) ReadHandoff(id string, stage int) (string, string, error) {
	target := s.ArtifactPath(id, stage)
	info, err := s.Stat(target)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", "", errors.New(ErrReadHandoffInvalid)
	}
	data, err := s.ReadFile(target)
	if err != nil {
		return "", "", err
	}
	text := string(data)
	if strings.TrimSpace(text) == "" {
		return "", "", errors.New(ErrReadHandoffInvalid)
	}
	return target, text, nil
}

func (s Store) writeFileMode(path string, data []byte, perm fs.FileMode) error {
	return s.WriteFile(path, data, perm)
}

type dbHandle struct {
	db   *base.DB
	refs int
}

var dbHandles = struct {
	sync.Mutex
	entries map[string]*dbHandle
}{entries: make(map[string]*dbHandle)}

func acquireDB(path string) (*base.DB, error) {
	dbHandles.Lock()
	defer dbHandles.Unlock()
	if handle, ok := dbHandles.entries[path]; ok {
		handle.refs++
		return handle.db, nil
	}
	db, err := base.OpenDB(path)
	if err != nil {
		return nil, err
	}
	dbHandles.entries[path] = &dbHandle{db: db, refs: 1}
	return db, nil
}

func releaseDB(path string) error {
	dbHandles.Lock()
	defer dbHandles.Unlock()
	handle, ok := dbHandles.entries[path]
	if !ok {
		return nil
	}
	handle.refs--
	if handle.refs > 0 {
		return nil
	}
	delete(dbHandles.entries, path)
	return handle.db.Close()
}

const (
	MaxCheckEntries     = 200
	MaxCheckTextBytes   = 32 << 10
	DefaultCheckCap     = 4 << 20
	DefaultCheckTimeout = 10 * time.Minute
)

type CheckOpts struct {
	MaxCheckMS int
	Coverage   bool
	Env        []string
	CapBytes   int
}

type CheckResult struct {
	Name      string       `json:"name"`
	Kind      string       `json:"kind"`
	Source    string       `json:"source,omitempty"`
	Argv      []string     `json:"argv"`
	Passed    bool         `json:"passed"`
	Code      int          `json:"code"`
	TimedOut  bool         `json:"timedOut,omitempty"`
	ElapsedMS int64        `json:"elapsedMs,omitempty"`
	Stdout    string       `json:"stdout,omitempty"`
	Stderr    string       `json:"stderr,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
	Error     string       `json:"error,omitempty"`
	Tests     []TestResult `json:"tests,omitempty"`
	Diags     []Diag       `json:"diags,omitempty"`
	Frames    []Frame      `json:"frames,omitempty"`
	Coverage  string       `json:"coverage,omitempty"`
}

type CheckReport struct {
	Cwd     string        `json:"cwd,omitempty"`
	Results []CheckResult `json:"results"`
}

func (r CheckReport) Passed() bool {
	for _, result := range r.Results {
		if !result.Passed {
			return false
		}
	}
	return true
}

func (r CheckReport) Failed() []string {
	var out []string
	for _, result := range r.Results {
		if result.Passed {
			continue
		}
		out = append(out, result.Name)
		for _, test := range result.Tests {
			if test.Action == "fail" {
				out = append(out, result.Name+"/"+test.Name)
			}
		}
	}
	return out
}

func ReportNames(report CheckReport) []string {
	names := make([]string, 0, len(report.Results))
	for _, result := range report.Results {
		names = append(names, result.Name)
	}
	return names
}

func (r CheckReport) Counts() (passed, failed int) {
	for _, result := range r.Results {
		if result.Passed {
			passed++
		} else {
			failed++
		}
	}
	return passed, failed
}

func RunChecks(ctx context.Context, root string, list []Check, opts CheckOpts) CheckReport {
	report := CheckReport{Cwd: root}
	for _, check := range list {
		report.Results = append(report.Results, runCheck(ctx, root, check, opts))
	}
	return report
}

func runCheck(ctx context.Context, root string, check Check, opts CheckOpts) CheckResult {
	argv := append([]string(nil), check.Argv...)
	result := CheckResult{Name: check.Name, Kind: check.Kind, Source: check.Source, Argv: argv}
	timeout := time.Duration(check.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	if opts.MaxCheckMS > 0 {
		limit := time.Duration(opts.MaxCheckMS) * time.Millisecond
		if limit > 0 && limit < timeout {
			timeout = limit
		}
	}
	if opts.Coverage && check.Kind == CheckTest && isGoTest(argv) {
		profile := filepath.Join(os.TempDir(), fmt.Sprintf("endmin-cover-%d.out", time.Now().UnixNano()))
		argv = append(argv, "-covermode=atomic", "-coverprofile="+profile)
		result.Argv = argv
		result.Coverage = profile
	}
	capBytes := opts.CapBytes
	if capBytes <= 0 {
		capBytes = DefaultCheckCap
	}
	env := opts.Env
	if check.Kind == CheckTrace {
		if env == nil {
			env = append([]string{}, os.Environ()...)
		} else {
			env = append([]string{}, env...)
		}
		env = append(env, "GOTRACEBACK=all")
	}
	started := time.Now()
	raw, err := base.RunCommand(ctx, root, argv, env, timeout, capBytes)
	result.ElapsedMS = time.Since(started).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		result.Code = -1
		clipResult(&result)
		return result
	}
	result.Code = raw.Code
	result.TimedOut = raw.TimedOut
	if raw.ContextErr != nil && !raw.TimedOut {
		result.Error = raw.ContextErr.Error()
	}
	result.Stdout = raw.Stdout
	result.Stderr = raw.Stderr
	result.Passed = raw.Code == 0 && !raw.TimedOut && raw.ContextErr == nil
	if check.Kind == CheckTrace {
		result.Frames = ParseTraceFrames(raw.Stderr+"\n"+raw.Stdout, root)
	} else if isGoTest(argv) {
		result.Tests = ParseTests(raw.Stdout)
		result.Frames = ParseFrames(raw.Stdout, root)
	}
	diagSource := raw.Stdout
	if check.Kind != CheckTest {
		diagSource += "\n" + raw.Stderr
	}
	result.Diags = ParseDiags(diagSource, root)
	clipResult(&result)
	return result
}

func clipResult(result *CheckResult) {
	if len(result.Stdout) > MaxCheckTextBytes {
		result.Stdout = result.Stdout[:MaxCheckTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Stderr) > MaxCheckTextBytes {
		result.Stderr = result.Stderr[:MaxCheckTextBytes] + "\n[output truncated]"
		result.Truncated = true
	}
	if len(result.Tests) > MaxCheckEntries {
		result.Tests = result.Tests[:MaxCheckEntries]
	}
	if len(result.Diags) > MaxCheckEntries {
		result.Diags = result.Diags[:MaxCheckEntries]
	}
	if len(result.Frames) > MaxCheckEntries {
		result.Frames = result.Frames[:MaxCheckEntries]
	}
}

func isGoTest(argv []string) bool {
	return len(argv) >= 2 && filepath.Base(argv[0]) == "go" && argv[1] == "test"
}

var ErrVFSOutside = errors.New("vfs: path outside the virtual root")

func canonicalRoot(prefix string) (string, error) {
	abs, err := filepath.Abs(prefix)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	current := abs
	var rest []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if len(rest) == 0 {
				return resolved, nil
			}
			slices.Reverse(rest)
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		rest = append(rest, filepath.Base(current))
		current = parent
	}
}

func (f *VFS) Contains(abs string) bool {
	_, ok := f.Rel(abs)
	return ok
}

func (f *VFS) Rel(abs string) (string, bool) {
	if !filepath.IsAbs(abs) {
		return "", false
	}
	cleaned := filepath.Clean(abs)
	for _, root := range f.roots {
		if rel, ok := relativeTo(root, cleaned); ok {
			return rel, true
		}
	}
	if runtime.GOOS != "windows" {
		return "", false
	}
	resolved := base.ResolveLenient(cleaned)
	for _, root := range f.roots {
		resolvedRoot := filepath.Clean(base.ResolveLenient(root))
		if !base.Within(resolvedRoot, resolved) {
			continue
		}
		if rel, ok := relFromPrefix(resolvedRoot, resolved); ok {
			return rel, true
		}
	}
	return "", false
}

func relFromPrefix(root, path string) (string, bool) {
	rootParts := strings.Split(strings.TrimRight(filepath.Clean(root), `/\`), string(filepath.Separator))
	pathParts := strings.Split(strings.TrimRight(filepath.Clean(path), `/\`), string(filepath.Separator))
	if len(pathParts) < len(rootParts) {
		return "", false
	}
	for i := range rootParts {
		if !strings.EqualFold(pathParts[i], rootParts[i]) {
			return "", false
		}
	}
	return strings.Join(pathParts[len(rootParts):], "/"), true
}

func relativeTo(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	switch {
	case rel == ".":
		return "", true
	case rel == "..", strings.HasPrefix(rel, "../"):
		return "", false
	}
	return rel, true
}

func (f *VFS) key(name string) (string, error) {
	if filepath.IsAbs(name) {
		rel, ok := f.Rel(name)
		if !ok {
			return "", ErrVFSOutside
		}
		return rel, nil
	}
	if !fs.ValidPath(name) {
		return "", fs.ErrInvalid
	}
	if name == "." {
		return "", nil
	}
	return name, nil
}

func joinKey(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
