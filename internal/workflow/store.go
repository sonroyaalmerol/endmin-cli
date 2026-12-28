package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const (
	runIDChars      = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	legacyStoreName = "workflow-store.db"
	locksDirName    = "workflow-locks"

	legacyFiles   = "files"
	metricsBucket = "metrics"
	historyBucket = "metrics_history"
	historyFilled = "~filled"
	keptPrefix    = "legacy/"
	modeBytes     = 4
	valueHeader   = 12

	insertState = `INSERT OR REPLACE INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, unixepoch())`
	countStored = `SELECT (SELECT COUNT(*) FROM vfs_files)
		+ (SELECT COUNT(*) FROM kv_state WHERE bucket = ? OR bucket >= 'legacy/' AND bucket < 'legacy0')`
)

var retiredBuckets = []string{"kvec", "kchunk", "kedge", "kentity"}

var ErrStoreNotMigrated = errors.New("workflow: the store of an older version is not migrated yet")

var recoveryNoteRe = regexp.MustCompile(`^recovery-\d+\.md$`)

type Store struct {
	AgentDir string
	FS       *VFS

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
	return filepath.Join(s.Workspace(), "stages", Stages[stage].Folder, "CONTEXT.md")
}

func (s Store) StageOutput(id string, stage int) string {
	return filepath.Join(s.RunDir(id), Stages[stage].Folder, stageOutputDir)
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
	s.handle.states.put(id, runState{version: version, state: st})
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

	workingObjectiveBytes    = 500
	workingCorrectionBytes   = 1600
	workingDecisionBytes     = 600
	workingBlockedBytes      = 500
	workingPendingBytes      = 700
	workingChangedBytes      = 400
	workingVerificationBytes = 500
	workingUnresolvedBytes   = 800
	workingRecordBytes       = 900
)

var (
	blockedHeadings  = []string{"Remaining risks", "Deviations", "Risks", "Open questions"}
	evidenceDetailRe = regexp.MustCompile(`^- (?:checks|counts|scope|new|unknown|fail|error|flaky)\b`)
)

func (s Store) WorkingContext(id string, input working.Input) (string, error) {
	st, err := s.ReadState(id)
	if err != nil {
		return "", err
	}
	if !ValidStage(st.Stage) {
		return "", fmt.Errorf("invalid stage %d", st.Stage)
	}
	sections, err := s.workingSections(id, st.Stage, st, input)
	if err != nil {
		return "", err
	}
	allocateContext(sections, st.Stage, input.RemainingTokens)
	return working.Render(id, Stages[st.Stage].Label, sections), nil
}

func (s Store) kickoffContext(id string, stage int, input working.Input) (string, error) {
	st, err := s.ReadState(id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	sections, err := s.workingSections(id, stage, st, input)
	if err != nil {
		return "", err
	}
	sections = slices.DeleteFunc(sections, func(section working.Section) bool { return section.InKickoff })
	allocateContext(sections, stage, 0)
	return working.Render(id, Stages[stage].Label, sections), nil
}

func allocateContext(sections []working.Section, stage int, remaining int64) {
	priorities := []string{WorkingCorrections, WorkingObjective}
	switch stage {
	case StageExecute:
		priorities = append(priorities, WorkingUnresolved, WorkingVerification, WorkingPending)
	case StagePlan:
		priorities = append(priorities, WorkingDecisions, WorkingRedo)
	default:
		priorities = append(priorities, WorkingBlocked, WorkingRedo)
	}
	const payloadBytesPerFreeToken = 1
	budget := ReadMorePartBytes * 2 / 3
	if remaining > 0 && remaining < int64(budget)/payloadBytesPerFreeToken {
		budget = max(budget/2, int(remaining)*payloadBytesPerFreeToken)
	}
	working.Allocate(sections, budget, priorities...)
}

func (s Store) workingSections(id string, stage int, st State, input working.Input) ([]working.Section, error) {
	run := s.RunDir(id)
	taskPath, overridesPath := filepath.Join(run, TaskNote), filepath.Join(run, OverridesNote)
	redoPath, recoveryPath := filepath.Join(run, RedoNote(stage)), filepath.Join(run, recoveryNote(st.Recoveries))
	touchedPath := filepath.Join(run, TouchedNote)
	designPath, planPath := s.ArtifactPath(id, StageDesign), s.ArtifactPath(id, StagePlan)
	records := map[string]string{taskPath: "", overridesPath: "", redoPath: "", touchedPath: ""}
	if stage <= StageDesign && st.Recoveries > 0 {
		records[recoveryPath] = ""
	}
	if stage > StageDesign && !st.Fast {
		stands, err := s.designStands(id, st)
		if err != nil {
			return nil, err
		}
		if stands {
			records[designPath] = ""
		}
	}
	if stage == StageExecute {
		records[planPath] = ""
	}
	for path := range records {
		data, err := s.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		records[path] = string(data)
	}
	checks, checkPath, err := s.latestChecks(id, input.CheckSummary)
	if err != nil {
		return nil, err
	}
	paths, err := s.workingRecords(id, stage)
	if err != nil {
		return nil, err
	}
	decisions, _ := spec.Section(records[designPath], "Decisions")
	var objective []string
	if task := strings.TrimSpace(records[taskPath]); task != "" {
		objective = []string{task}
	}
	st.AdoptPlan(PlanDigestOf(records[planPath]))
	steps := spec.Steps(records[planPath])
	pending := pendingSteps(steps, st)
	return []working.Section{
		{Title: WorkingObjective, Items: objective, Source: taskPath, Limit: workingObjectiveBytes, InKickoff: true},
		{Title: WorkingCorrections, Items: working.Corrections(records[overridesPath], input.Steered), Limit: workingCorrectionBytes, LatestFirst: true, InKickoff: true},
		{Title: WorkingRedo, Items: working.Entries(records[redoPath]), Source: redoPath, Limit: workingBlockedBytes, LatestFirst: true, InKickoff: true},
		{Title: WorkingBlocked, Items: blockers(records[recoveryPath]), Source: recoveryPath, Limit: workingBlockedBytes, InKickoff: true},
		{Title: WorkingDecisions, Items: working.Entries(decisions), Source: designPath, Limit: workingDecisionBytes, InKickoff: stage == StagePlan},
		{Title: WorkingPending, Items: pending, Source: planPath, Limit: workingPendingBytes, InKickoff: len(pending) == len(steps)},
		{Title: WorkingChanged, Items: strings.FieldsFunc(records[touchedPath], func(r rune) bool { return r == '\n' }), Limit: workingChangedBytes},
		{Title: WorkingVerification, Items: checks, Source: checkPath, Limit: workingVerificationBytes},
		{Title: WorkingUnresolved, Items: unresolved(st), Limit: workingUnresolvedBytes},
		{Title: WorkingRecords, Items: paths, Limit: workingRecordBytes, InKickoff: true},
	}, nil
}

func (s Store) designStands(id string, st State) (bool, error) {
	design, err := s.Stat(s.ArtifactPath(id, StageDesign))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	run := s.RunDir(id)
	for _, path := range []string{
		s.ArtifactPath(id, StageResearch),
		filepath.Join(run, RedoNote(StageResearch)),
		filepath.Join(run, RedoNote(StageDesign)),
		filepath.Join(run, recoveryNote(st.Recoveries)),
	} {
		later, err := s.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if later.ModTime().After(design.ModTime()) {
			return false, nil
		}
	}
	return true, nil
}

func (s Store) latestChecks(id string, summarize func([]byte) []string) ([]string, string, error) {
	dir := filepath.Join(s.RunDir(id), EvidenceDir)
	entries, err := s.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	latest, seq := "", 0
	for _, entry := range entries {
		prefix, suffix, _ := strings.Cut(entry.Name(), "-")
		structured := suffix == EvidenceCheck+".json" && summarize != nil
		if !structured && suffix != EvidenceCheck+".md" {
			continue
		}
		if n, err := strconv.Atoi(prefix); err == nil && (n > seq || n == seq && structured) {
			latest, seq = entry.Name(), n
		}
	}
	if latest == "" {
		return nil, "", nil
	}
	path := filepath.Join(dir, latest)
	data, err := s.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if filepath.Ext(latest) == ".json" {
		return summarize(data), path, nil
	}
	title, details, _ := strings.Cut(string(data), "\n")
	items := []string{strings.TrimPrefix(title, "# ")}
	for line := range strings.SplitSeq(details, "\n") {
		if evidenceDetailRe.MatchString(line) {
			items = append(items, strings.TrimPrefix(line, "- "))
		}
	}
	return items, path, nil
}

func (s Store) workingRecords(id string, stage int) ([]string, error) {
	paths := []string{s.ContractPath(stage)}
	if stage > StageResearch {
		paths = append(paths, s.ArtifactPath(id, stage-1))
	}
	notes, err := s.stageNotes(id)
	if err != nil {
		return nil, err
	}
	for _, note := range notes {
		name := filepath.Base(note)
		if name == ReturnedNote || name == FastStopNote || name == EarlierRunNote && stage == StageResearch {
			paths = append(paths, note)
		}
	}
	return paths, nil
}

func blockers(recovery string) []string {
	for _, heading := range blockedHeadings {
		body, _ := spec.Section(recovery, heading)
		if entries := working.Entries(body); len(entries) > 0 {
			return entries
		}
	}
	return working.Entries(recovery)
}

func pendingSteps(steps []string, st State) []string {
	var pending []string
	for i, step := range steps {
		if st.PlanStepApproved(i + 1) {
			continue
		}
		title := strings.TrimLeft(base.FirstLine(strings.TrimSpace(step)), "#-*+ ")
		pending = append(pending, fmt.Sprintf("step %d of %d: %s", i+1, len(steps), title))
	}
	return pending
}

func unresolved(st State) []string {
	items := working.Entries(st.PassReviewPending)
	if len(st.PassReviewFiles) > 0 {
		items = append(items, fmt.Sprintf(WorkingUnapprovedFmt, strings.Join(st.PassReviewFiles, ", ")))
	}
	if st.PassReviewMissed != "" {
		items = append(items, fmt.Sprintf(WorkingUnreviewedFmt, st.PassReviewMissed))
	}
	if st.Stalled != "" {
		items = append(items, fmt.Sprintf(WorkingStalledFmt, st.Stalled))
	}
	if st.RefineStalled != "" {
		items = append(items, fmt.Sprintf(WorkingRefineFmt, st.RefineStalled))
	}
	return items
}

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
	stored := &storeImport{files: h.engine.Artifacts.Writer(), seed: maphash.MakeSeed()}
	_, err := migrate.WorkflowStoreDB(tier1.RootContext{}, h.engine.DB, filepath.Join(agentDir, legacyStoreName), migrate.Destination[migrate.Entry]{
		Write: stored.write,
		Count: stored.count,
	})
	return err
}

func countedMetrics(tx *sql.Tx) (count int, err error) {
	err = tx.QueryRowContext(tier1.RootContext{}, countMetrics).Scan(&count)
	return count, err
}

type storeImport struct {
	files *artifact.Writer
	seed  maphash.Seed

	tx        *sql.Tx
	inMetrics map[uint64]int
	discarded int
	handoffs  []migrate.Entry
}

func (i *storeImport) join(tx *sql.Tx) {
	if i.tx != tx {
		i.tx, i.inMetrics, i.discarded, i.handoffs = tx, map[uint64]int{}, 0, nil
	}
}

func (i *storeImport) putLegacy(tx *sql.Tx, entry migrate.Entry) error {
	return putFile(tx, i.files, entry.Key, vfsFile{
		data:  entry.Value[valueHeader:],
		perm:  fs.FileMode(binary.BigEndian.Uint32(entry.Value)),
		mtime: time.Unix(0, int64(binary.BigEndian.Uint64(entry.Value[modeBytes:valueHeader]))),
	})
}

func (i *storeImport) write(tx *sql.Tx, entry migrate.Entry) error {
	i.join(tx)
	switch {
	case entry.Bucket == legacyFiles && len(entry.Value) >= valueHeader:
		if _, handoff := handoffURI(entry.Key); handoff {
			i.handoffs = append(i.handoffs, entry)
			return nil
		}
		return i.putLegacy(tx, entry)
	case entry.Bucket == metricsBucket:
		runID, _, _ := strings.Cut(entry.Key, "/")
		i.inMetrics[maphash.Bytes(i.seed, entry.Value)]++
		return i.addMetric(tx, entry.Value, runID)
	case entry.Bucket == historyBucket:
		sum := maphash.Bytes(i.seed, entry.Value)
		if entry.Key == historyFilled || i.inMetrics[sum] > 0 {
			i.inMetrics[sum]--
			i.discarded++
			return nil
		}
		return i.addMetric(tx, entry.Value, "")
	case slices.Contains(retiredBuckets, entry.Bucket):
		i.discarded++
		return nil
	}
	bucket := entry.Bucket
	if bucket != briefBucket {
		bucket = keptPrefix + bucket
	}
	_, err := tx.ExecContext(tier1.RootContext{}, insertState, bucket, entry.Key, entry.Value)
	return err
}

func (i *storeImport) addMetric(tx *sql.Tx, line []byte, runID string) error {
	stream, at := metricKey(line)
	if at.IsZero() {
		i.discarded++
		return nil
	}
	if runID != "" && stream != runID {
		var envelope metrics.Envelope
		if err := json.Unmarshal(line, &envelope); err != nil {
			return err
		}
		envelope.Scope.RunID = runID
		var err error
		if line, err = json.Marshal(envelope); err != nil {
			return err
		}
	}
	if runID != "" {
		stream = runID
	}
	_, err := queueMetric(tx, stream, at, line)
	return err
}

func (i *storeImport) count(tx *sql.Tx) (int, error) {
	i.join(tx)
	for _, entry := range i.handoffs {
		if err := i.putLegacy(tx, entry); err != nil {
			return 0, err
		}
	}
	i.handoffs = nil
	logged, err := countedMetrics(tx)
	if err != nil {
		return 0, err
	}
	var stored int
	err = tx.QueryRowContext(tier1.RootContext{}, countStored, briefBucket).Scan(&stored)
	return stored + logged + i.discarded, err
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
	resolved := fspath.ResolveLenient(cleaned)
	for _, root := range f.roots {
		resolvedRoot := filepath.Clean(fspath.ResolveLenient(root))
		if !fspath.Within(resolvedRoot, resolved) {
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
