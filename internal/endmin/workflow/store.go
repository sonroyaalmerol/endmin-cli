package workflow

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/knowledge"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/filelock"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	runIDChars   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	storeDBName  = "workflow-store.db"
	locksDirName = "workflow-locks"
)

var recoveryNoteRe = regexp.MustCompile(`^recovery-\d+\.md$`)

type Store struct {
	AgentDir string
	FS       *vfs.FS

	db      *workflowdb.DB
	dbPath  string
	openErr error
}

func New(agentDir string) Store {
	store, err := Open(agentDir)
	if err != nil {
		abs, absErr := filepath.Abs(agentDir)
		if absErr != nil {
			abs = agentDir
		}
		return Store{AgentDir: abs, openErr: err}
	}
	return store
}

func Open(agentDir string) (Store, error) {
	abs, err := filepath.Abs(agentDir)
	if err != nil {
		return Store{}, err
	}
	dbPath := filepath.Join(abs, storeDBName)
	db, err := acquireDB(dbPath)
	if err != nil {
		return Store{}, err
	}
	fsys, err := vfs.New(db, filepath.Join(abs, "workflows", "workflow"), assetFS(), knowledge.NewOverlay(db))
	if err != nil {
		return Store{}, errors.Join(err, releaseDB(dbPath))
	}
	store := Store{AgentDir: abs, FS: fsys, db: db, dbPath: dbPath}
	if err := store.seed(); err != nil {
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

func (s Store) DB() *workflowdb.DB {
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
		return vfs.ErrOutside
	}
	return s.FS.WriteFile(path, data, perm)
}

func (s Store) AppendFile(path string, data []byte, perm fs.FileMode) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return vfs.ErrOutside
	}
	return s.FS.AppendFile(path, data, perm)
}

func (s Store) CreateExclusive(path string, data []byte, perm fs.FileMode) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return vfs.ErrOutside
	}
	return s.FS.CreateExclusive(path, data, perm)
}

func (s Store) Remove(path string) error {
	if err := s.ready(); err != nil {
		return err
	}
	if !s.FS.Contains(path) {
		return vfs.ErrOutside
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
		return nil, vfs.ErrOutside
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
		return vfs.ErrNoStore
	}
	return nil
}

type PriorRef struct {
	ID   string
	Path string
}

type CreateRunOpts struct {
	Cwd     string
	Task    string
	Context string
	Stage   int
	Prior   *PriorRef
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
		taskBody := opts.Task + "\n"
		if opts.Prior != nil {
			taskBody += fmt.Sprintf(FollowUpNoteFmt, opts.Prior.ID)
		}
		if err := s.writeFileMode(filepath.Join(root, "task.md"), []byte(taskBody), 0o600); err != nil {
			return "", "", err
		}
		if opts.Prior != nil {
			priorBytes, err := s.ReadFile(opts.Prior.Path)
			if err != nil {
				return "", "", err
			}
			if err := s.writeFileMode(filepath.Join(root, "prior.md"), priorBytes, 0o600); err != nil {
				return "", "", err
			}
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
	SessionID        string   `json:"sessionId"`
	Stage            int      `json:"stage"`
	Attempt          int      `json:"attempt,omitempty"`
	Revises          int      `json:"revises,omitempty"`
	ScoutCalls       int      `json:"scoutCalls,omitempty"`
	Completed        bool     `json:"completed,omitempty"`
	Paused           bool     `json:"paused,omitempty"`
	Recoveries       int      `json:"recoveries,omitempty"`
	Escalated        bool     `json:"escalated,omitempty"`
	Outcome          Outcome  `json:"outcome,omitempty"`
	Jump             *int     `json:"jump,omitempty"`
	Cancelled        bool     `json:"cancelled,omitempty"`
	Fast             bool     `json:"fast,omitempty"`
	FastTokens       int64    `json:"fastTokens,omitempty"`
	FastContext      int64    `json:"fastContext,omitempty"`
	PeakContext      int64    `json:"peakContext,omitempty"`
	FastWindow       int64    `json:"fastWindow,omitempty"`
	FastTurns        int      `json:"fastTurns,omitempty"`
	FastYellowTokens int64    `json:"fastYellowTokens,omitempty"`
	FastRedTokens    int64    `json:"fastRedTokens,omitempty"`
	FastYellowTurns  int      `json:"fastYellowTurns,omitempty"`
	FastRedTurns     int      `json:"fastRedTurns,omitempty"`
	FastTuneSamples  int      `json:"fastTuneSamples,omitempty"`
	FastYellow       bool     `json:"fastYellow,omitempty"`
	FastWarned       bool     `json:"fastWarned,omitempty"`
	FastRedWarned    bool     `json:"fastRedWarned,omitempty"`
	FastReason       string   `json:"fastReason,omitempty"`
	FastTripped      bool     `json:"fastTripped,omitempty"`
	FastSent         bool     `json:"fastSent,omitempty"`
	FastTouched      []string `json:"fastTouched,omitempty"`
	NoFast           bool     `json:"noFast,omitempty"`
}

func (s Store) ReadState(id string) (State, error) {
	data, err := s.ReadFile(filepath.Join(s.RunDir(id), "state.json"))
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, err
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

func (s Store) AssertActive(marker ports.Marker, sessionID string) (State, error) {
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
	return filelock.Lock(filepath.Join(dir, id+"."+kind+".lock"))
}

func (s Store) AcquireAdvanceLock(id string) (func() error, error) {
	dir := filepath.Join(s.AgentDir, locksDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock := filepath.Join(dir, id+".advance.lock")
	f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return nil, errors.Join(err, os.Remove(lock))
	}
	return func() error {
		err := os.Remove(lock)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}, nil
}

func (s Store) WriteNote(id, name, content string) (string, error) {
	target := filepath.Join(s.RunDir(id), name)
	if err := s.WriteFile(target, []byte(content), 0o600); err != nil {
		return "", err
	}
	return target, nil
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
		if recoveryNoteRe.MatchString(name) || name == "overrides.md" || name == "prior.md" || name == "fast-stop.md" {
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
	db   *workflowdb.DB
	refs int
}

var dbHandles = struct {
	sync.Mutex
	entries map[string]*dbHandle
}{entries: make(map[string]*dbHandle)}

func acquireDB(path string) (*workflowdb.DB, error) {
	dbHandles.Lock()
	defer dbHandles.Unlock()
	if handle, ok := dbHandles.entries[path]; ok {
		handle.refs++
		return handle.db, nil
	}
	db, err := workflowdb.Open(path)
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
