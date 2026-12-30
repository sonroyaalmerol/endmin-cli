package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/legacyimport"
)

const (
	runIDChars      = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	legacyStoreName = "workflow-store.db"
	locksDirName    = "workflow-locks"
)

var ErrStoreNotMigrated = errors.New("workflow: the store of an older version is not migrated yet")

var recoveryNoteRe = regexp.MustCompile(`^recovery-\d+\.md$`)

type Store struct {
	AgentDir string
	FS       *VFS
	// Flow are the stages of the runs the store is used for; nil for those of
	// the coding workflow.
	Flow *flow.Definition

	handle  *storeHandle
	openErr error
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
	handle, err := acquireStore(abs)
	if err != nil {
		return Store{}, err
	}
	fsys, err := NewVFS(handle.engine, workspacePath(abs), contracts, nil)
	if err != nil {
		return Store{}, errors.Join(err, releaseStore(abs))
	}
	store := Store{AgentDir: abs, FS: fsys, handle: handle}
	if err := store.seed(contracts); err != nil {
		return Store{}, errors.Join(err, store.Close())
	}
	return store, nil
}

func OpenReadOnly(agentDir string) (Store, error) {
	abs, err := filepath.Abs(agentDir)
	if err != nil {
		return Store{}, err
	}
	legacyStore, err := migrate.IsLegacyKV(filepath.Join(abs, legacyStoreName))
	if err != nil {
		return Store{}, err
	}
	legacyMetrics, err := migrate.HasLegacyPartlog(filepath.Join(abs, metricsDir))
	if err != nil {
		return Store{}, err
	}
	stored, err := storage.Exists(abs)
	if err != nil {
		return Store{}, err
	}
	switch {
	case !stored && (legacyStore || legacyMetrics):
		return Store{}, fmt.Errorf("%w: %s", ErrStoreNotMigrated, abs)
	case !stored:
		return Store{}, fmt.Errorf("workflow: no store in %s: %w", abs, fs.ErrNotExist)
	}
	handle, err := openReadOnlyHandle(abs)
	if err != nil {
		return Store{}, err
	}
	for _, source := range []struct {
		found    bool
		imported func(context.Context, *tier1.DB) (bool, error)
	}{
		{legacyStore, migrate.WorkflowStoreApplied},
		{legacyMetrics, migrate.PartlogMetricsApplied},
	} {
		if !source.found {
			continue
		}
		imported, err := source.imported(tier1.RootContext{}, handle.engine.DB)
		if err == nil && !imported {
			err = fmt.Errorf("%w: %s", ErrStoreNotMigrated, abs)
		}
		if err != nil {
			return Store{}, errors.Join(err, handle.close())
		}
	}
	fsys, err := NewVFS(handle.engine, workspacePath(abs), nil, nil)
	if err != nil {
		return Store{}, errors.Join(err, handle.close())
	}
	fsys.readOnly = true
	return Store{AgentDir: abs, FS: fsys, handle: handle}, nil
}

func openReadOnlyHandle(agentDir string) (*storeHandle, error) {
	engine, err := storage.OpenEngineReadOnly(tier1.RootContext{}, agentDir)
	if err != nil {
		return nil, err
	}
	log, err := storage.OpenMetricLogReadOnly(agentDir)
	if err != nil {
		return nil, errors.Join(err, engine.Close())
	}
	return newStoreHandle(engine, log), nil
}

func (s Store) Close() error {
	if s.handle == nil {
		return s.openErr
	}
	if s.FS.readOnly {
		return s.handle.close()
	}
	return releaseStore(s.AgentDir)
}

func (s Store) writable() error {
	if err := s.ready(); err != nil {
		return err
	}
	if s.FS.readOnly {
		return ErrVFSReadOnly
	}
	return nil
}

func workspacePath(agentDir string) string {
	return filepath.Join(agentDir, "workflows", "workflow")
}

// stages are the stages of the runs.
func (s Store) stages() *flow.Definition {
	if s.Flow == nil {
		return Coding
	}
	return s.Flow
}

func (s Store) Workspace() string {
	return workspacePath(s.AgentDir)
}

func (s Store) RunsDir() string {
	return filepath.Join(s.Workspace(), runsDir)
}

func (s Store) RunDir(id string) string {
	return filepath.Join(s.RunsDir(), id)
}

func (s Store) ContractPath(stage int) string {
	return filepath.Join(s.Workspace(), "stages", s.stages().Stages[stage].Folder, "CONTEXT.md")
}

func (s Store) StageOutput(id string, stage int) string {
	return filepath.Join(s.RunDir(id), s.stages().Stages[stage].Folder, stageOutputDir)
}

func (s Store) ArtifactPath(id string, stage int) string {
	return filepath.Join(s.StageOutput(id, stage), s.stages().Stages[stage].Artifact)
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

// ListRuns returns the ids of stored workflow runs in sorted order.
func (s Store) ListRuns() ([]string, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	root, ok := s.FS.Rel(s.RunsDir())
	if !ok {
		return nil, nil
	}
	names, err := s.FS.namesUnder(root)
	return slices.DeleteFunc(names, func(name string) bool { return !ValidRunID(name) }), err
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
	if err := s.writeFileMode(filepath.Join(root, cwdFile), []byte(opts.Cwd), 0o600); err != nil {
		return "", "", err
	}
	if opts.Task != "" {
		if err := s.writeFileMode(filepath.Join(root, TaskNote), []byte(opts.Task+"\n"), 0o600); err != nil {
			return "", "", err
		}
		if opts.Stage > 0 {
			if !s.stages().Valid(opts.Stage) {
				return "", "", fmt.Errorf("invalid stage %d", opts.Stage)
			}
			seed := opts.Context
			if strings.TrimSpace(seed) == "" {
				seed = opts.Task
			}
			inputPath := s.ArtifactPath(id, s.stages().Prior(opts.Stage))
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

type WorkerPass struct {
	Assignment   string           `json:"assignment"`
	Before       changes.Snapshot `json:"before"`
	Stop         string           `json:"stop,omitempty"`
	Changed      []string         `json:"changed,omitempty"`
	RecentTools  string           `json:"recentTools,omitempty"`
	Verification string           `json:"verification,omitempty"`
}

type State struct {
	Worker *WorkerPass `json:"worker,omitempty"`
	// Workflow names the workflow of the run; empty for coding.
	Workflow          string                    `json:"workflow,omitempty"`
	SessionID         string                    `json:"sessionId"`
	Stage             int                       `json:"stage"`
	Attempt           int                       `json:"attempt,omitempty"`
	Revises           int                       `json:"revises,omitempty"`
	ImplementCalls    int                       `json:"implementCalls,omitempty"`
	RefineCalls       int                       `json:"refineCalls,omitempty"`
	Trails            map[string]progress.Trail `json:"trails,omitempty"`
	Stalled           string                    `json:"stalled,omitempty"`
	RefineStalled     string                    `json:"refineStalled,omitempty"`
	PassReviewPending string                    `json:"passReviewPending,omitempty"`
	PassReviewFiles   []string                  `json:"passReviewFiles,omitempty"`
	Completed         bool                      `json:"completed,omitempty"`
	Unverified        bool                      `json:"unverified,omitempty"`
	OpenFindings      map[string]string         `json:"openFindings,omitempty"`
	PassReviewReturns int                       `json:"passReviewReturns,omitempty"`
	Paused            bool                      `json:"paused,omitempty"`
	Recoveries        int                       `json:"recoveries,omitempty"`
	Escalated         bool                      `json:"escalated,omitempty"`
	Outcome           Outcome                   `json:"outcome,omitempty"`
	Jump              *int                      `json:"jump,omitempty"`
	Cancelled         bool                      `json:"cancelled,omitempty"`
	Fast              bool                      `json:"fast,omitempty"`
	FastTokens        int64                     `json:"fastTokens,omitempty"`
	FastContext       int64                     `json:"fastContext,omitempty"`
	PeakContext       int64                     `json:"peakContext,omitempty"`
	FastWindow        int64                     `json:"fastWindow,omitempty"`
	FastTurns         int                       `json:"fastTurns,omitempty"`
	FastYellowTokens  int64                     `json:"fastYellowTokens,omitempty"`
	FastRedTokens     int64                     `json:"fastRedTokens,omitempty"`
	FastYellowTurns   int                       `json:"fastYellowTurns,omitempty"`
	FastRedTurns      int                       `json:"fastRedTurns,omitempty"`
	FastTuneSamples   int                       `json:"fastTuneSamples,omitempty"`
	FastYellow        bool                      `json:"fastYellow,omitempty"`
	FastWarned        bool                      `json:"fastWarned,omitempty"`
	FastRedWarned     bool                      `json:"fastRedWarned,omitempty"`
	FastReason        string                    `json:"fastReason,omitempty"`
	FastTripped       bool                      `json:"fastTripped,omitempty"`
	FastSent          bool                      `json:"fastSent,omitempty"`
	FastTouched       []string                  `json:"fastTouched,omitempty"`
	NoFast            bool                      `json:"noFast,omitempty"`
	NoImplementer     bool                      `json:"noImplementer,omitempty"`
	WorkerFailures    int                       `json:"workerFailures,omitempty"`
	// PassReviewMissed is the assignment of the last pass while its review has
	// given no verdict.
	PassReviewMissed string `json:"passReviewMissed,omitempty"`
	// Waiting names the workflow the run called and waits for.
	Waiting string `json:"waiting,omitempty"`
	// Receipts are the stage's worker receipts, kept while it waits.
	Receipts           []json.RawMessage `json:"receipts,omitempty"`
	PlanDigest         string            `json:"planDigest,omitempty"`
	PlanApprovals      map[int]bool      `json:"planApprovals,omitempty"`
	LegacyPlanApproved int               `json:"planApproved,omitempty"`
}

func PlanDigestOf(plan string) string {
	sum := sha256.Sum256([]byte(plan))
	return hex.EncodeToString(sum[:])
}

func (st *State) AdoptPlan(digest string) {
	if st.PlanDigest != "" && st.PlanDigest != digest {
		st.PlanApprovals, st.LegacyPlanApproved = nil, 0
	}
	st.PlanDigest = digest
}

func (st *State) ApprovePlanStep(step int) {
	if st.PlanApprovals == nil {
		st.PlanApprovals = map[int]bool{}
	}
	st.PlanApprovals[step] = true
}

func (st State) PlanStepApproved(step int) bool {
	return step <= st.LegacyPlanApproved || st.PlanApprovals[step]
}

const maxCachedStates = 64

type runState struct {
	version int64
	state   State
	missing bool
}

type stateCache struct {
	mu   sync.Mutex
	runs map[string]runState
}

func (c *stateCache) get(id string, version int64) (State, bool, error) {
	c.mu.Lock()
	cached, ok := c.runs[id]
	c.mu.Unlock()
	if !ok || cached.version != version {
		return State{}, false, nil
	}
	if cached.missing {
		return State{}, true, fs.ErrNotExist
	}
	return cached.state.clone(), true, nil
}

func (c *stateCache) put(id string, entry runState) {
	entry.state = entry.state.clone()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.runs) >= maxCachedStates {
		clear(c.runs)
	}
	c.runs[id] = entry
}

func (st State) clone() State {
	if st.Jump != nil {
		jump := *st.Jump
		st.Jump = &jump
	}
	if st.Worker != nil {
		worker := *st.Worker
		worker.Before.Prints = maps.Clone(worker.Before.Prints)
		worker.Changed = slices.Clone(worker.Changed)
		st.Worker = &worker
	}
	st.FastTouched = slices.Clone(st.FastTouched)
	st.PassReviewFiles = slices.Clone(st.PassReviewFiles)
	st.PlanApprovals = maps.Clone(st.PlanApprovals)
	st.Receipts = slices.Clone(st.Receipts)
	for i, receipt := range st.Receipts {
		st.Receipts[i] = slices.Clone(receipt)
	}
	if st.Trails != nil {
		trails := make(map[string]progress.Trail, len(st.Trails))
		for name, trail := range st.Trails {
			trails[name] = slices.Clone(trail)
		}
		st.Trails = trails
	}
	return st
}

func (s Store) ReadState(id string) (State, error) {
	if err := s.ready(); err != nil {
		return State{}, err
	}
	version, err := s.handle.engine.DB.DataVersion(tier1.RootContext{})
	if err != nil {
		return State{}, err
	}
	if st, ok, err := s.handle.states.get(id, version); ok {
		return st, err
	}
	data, err := s.ReadFile(filepath.Join(s.RunDir(id), "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		s.handle.states.put(id, runState{version: version, missing: true})
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := base.Unmarshal(data, &st); err != nil {
		return State{}, err
	}
	if st.Workflow == "" {
		st.leaveDesign()
	}
	s.handle.states.put(id, runState{version: version, state: st})
	return st, nil
}

// leaveDesign takes a run that an earlier release left in Design, or about to
// enter it, to Plan. What Design handed on is Plan's input, not its outcome.
func (st *State) leaveDesign() {
	if st.Stage == stageDesign {
		st.Stage, st.Outcome = StagePlan, ""
	}
	if st.Jump != nil {
		st.Jump = new(Coding.Current(*st.Jump))
	}
}

func (s Store) SaveState(id string, next State) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return s.WriteFile(filepath.Join(s.RunDir(id), "state.json"), data, 0o600)
}

func (s Store) UpdateState(id string, patch func(*State)) (_ State, err error) {
	if err := s.writable(); err != nil {
		return State{}, err
	}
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
	return fileio.Lock(filepath.Join(dir, id+"."+kind+".lock"))
}

func (s Store) AcquireAdvanceLock(id string) (func() error, error) {
	if err := s.writable(); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.AgentDir, locksDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return fileio.TryLock(filepath.Join(dir, id+".advance.lock"))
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
func RedoNote(stage StageSpec) string {
	return redoNotePrefix + stage.Name + ".md"
}

// ClearRedo removes the redo note of a stage that has handed off.
func (s Store) ClearRedo(id string, stage int) error {
	err := s.Remove(filepath.Join(s.RunDir(id), RedoNote(s.stages().Stages[stage])))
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
	return s.WriteNote(id, recoveryNote(num), string(data))
}

func recoveryNote(num int) string { return fmt.Sprintf("recovery-%d.md", num) }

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
		if recoveryNoteRe.MatchString(name) || name == OverridesNote || name == EarlierRunNote || name == ReturnedNote || name == FastStopNote || strings.HasPrefix(name, redoNotePrefix) {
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

const (
	TaskNote     = "task.md"
	FastStopNote = "fast-stop.md"

	TouchedNote   = "touched.txt"
	EvidenceDir   = "evidence"
	EvidenceCheck = "check"
)

func (s Store) Artifacts() *artifact.Store {
	if s.handle == nil {
		return nil
	}
	return s.handle.engine.Artifacts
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

type storeHandle struct {
	engine  *storage.Engine
	metrics *segment.Log
	states  *stateCache
	refs    int
}

func newStoreHandle(engine *storage.Engine, log *segment.Log) *storeHandle {
	return &storeHandle{engine: engine, metrics: log, states: &stateCache{runs: map[string]runState{}}, refs: 1}
}

func (h *storeHandle) close() error {
	return errors.Join(h.metrics.Close(), h.engine.Close())
}

var storeHandles = struct {
	sync.Mutex
	entries map[string]*storeHandle
}{entries: make(map[string]*storeHandle)}

func acquireStore(agentDir string) (*storeHandle, error) {
	storeHandles.Lock()
	defer storeHandles.Unlock()
	if handle, ok := storeHandles.entries[agentDir]; ok {
		handle.refs++
		return handle, nil
	}
	engine, err := storage.OpenEngine(tier1.RootContext{}, agentDir)
	if err != nil {
		return nil, err
	}
	log, err := storage.OpenMetricLog(agentDir)
	if err != nil {
		return nil, errors.Join(err, engine.Close())
	}
	handle := newStoreHandle(engine, log)
	if err := handle.importLegacy(agentDir); err != nil {
		return nil, errors.Join(err, handle.close())
	}
	storeHandles.entries[agentDir] = handle
	return handle, nil
}

func releaseStore(agentDir string) error {
	storeHandles.Lock()
	defer storeHandles.Unlock()
	handle, ok := storeHandles.entries[agentDir]
	if !ok {
		return nil
	}
	handle.refs--
	if handle.refs > 0 {
		return nil
	}
	delete(storeHandles.entries, agentDir)
	return handle.close()
}

func (h *storeHandle) importLegacy(agentDir string) error {
	if _, err := migrate.PartlogMetrics(tier1.RootContext{}, h.engine.DB, filepath.Join(agentDir, metricsDir), migrate.Destination[[]byte]{
		Write: func(tx *sql.Tx, line []byte) error {
			runID, at := metricKey(line)
			_, err := queueMetric(tx, runID, at, line)
			return err
		},
		Count: countedMetrics,
	}); err != nil {
		return err
	}
	writer := h.engine.Artifacts.Writer()
	_, err := migrate.WorkflowStoreDB(tier1.RootContext{}, h.engine.DB, filepath.Join(agentDir, legacyStoreName), legacyimport.Destination(legacyimport.Workspace{
		BriefBucket: briefBucket,
		PutFile: func(tx *sql.Tx, key string, data []byte, perm fs.FileMode, mtime time.Time) error {
			return putFile(tx, writer, key, vfsFile{data: data, perm: perm, mtime: mtime})
		},
		IsHandoff: func(key string) bool {
			_, handoff := handoffURI(key)
			return handoff
		},
		MetricKey: metricKey,
		QueueMetric: func(tx *sql.Tx, runID string, at time.Time, line []byte) error {
			_, err := queueMetric(tx, runID, at, line)
			return err
		},
		CountMetrics: countedMetrics,
	}))
	return err
}

func countedMetrics(tx *sql.Tx) (count int, err error) {
	err = tx.QueryRowContext(tier1.RootContext{}, countMetrics).Scan(&count)
	return count, err
}
