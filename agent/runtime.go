package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/borrowcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/scratch"
)

const (
	DefaultCancelGrace       = 10 * time.Second
	DefaultPermissionTimeout = 5 * time.Minute
	DefaultInitTimeout       = 60 * time.Second
	closeTimeout             = 5 * time.Second

	VerifiedAgyVersion = "1.5.22"
)

var (
	ErrBusy              = errors.New("agent: session busy")
	ErrClosed            = errors.New("agent: closed")
	ErrNotFound          = errors.New("agent: not found")
	ErrPathDenied        = errors.New("agent: path outside workspace")
	ErrInvalidOption     = errors.New("agent: invalid permission option")
	ErrNoOption          = errors.New("agent: no matching permission option")
	ErrPermissionDenied  = errors.New("agent: permission denied")
	ErrCancelTimeout     = errors.New("agent: cancel timed out")
	ErrProcessExited     = errors.New("agent: process exited")
	ErrInvalidVerdict    = errors.New("agent: invalid verdict")
	ErrResumeUnsupported = errors.New("agent: the agent does not advertise session resume")
	ErrVirtualWrite      = errors.New("agent: the path is a workflow virtual file; use workflow_handoff to save run files and workflow_read to read them")
)

type VirtualFS interface {
	Contains(path string) bool
	ReadFile(path string) ([]byte, error)
}

type Options struct {
	Path              string
	Args              []string
	RawArgs           bool
	Dir               string
	Env               []string
	ScratchDir        string
	AddDirs           []string
	Agent             string
	GeminiDir         string
	LogFile           string
	Starter           acp.Starter
	Stderr            io.Writer
	Policy            PermissionPolicy
	FileSystem        bool
	Buffer            int
	CancelGrace       time.Duration
	PermissionTimeout time.Duration
	InitTimeout       time.Duration
	ExpectVersion     string
	Logger            *slog.Logger
}

type Runtime struct {
	proc *acp.Process
	bus  *pubsub.Bus[Event]

	cancelGrace time.Duration
	logger      *slog.Logger
	ctx         context.Context
	cancel      context.CancelFunc
	policy      atomic.Pointer[PermissionPolicy]
	steering    atomic.Pointer[func(string) []string]
	perms       *permissionBroker

	wg   sync.WaitGroup
	done chan struct{}

	mu       sync.Mutex
	sessions map[string]*Session
	closed   bool

	virtualMu sync.RWMutex
	virtual   VirtualFS

	scratch *scratch.Dir
}

func (r *Runtime) SetVirtualFS(v VirtualFS) {
	r.virtualMu.Lock()
	defer r.virtualMu.Unlock()
	r.virtual = v
}

func (r *Runtime) SetSteeringSource(fn func(sessionID string) []string) {
	if fn == nil {
		r.steering.Store(nil)
		return
	}
	r.steering.Store(&fn)
}

func (r *Runtime) virtualFS() VirtualFS {
	r.virtualMu.RLock()
	defer r.virtualMu.RUnlock()
	return r.virtual
}

func (r *Runtime) ScratchDir() string {
	if r.scratch == nil {
		return ""
	}
	return r.scratch.Path()
}

func (r *Runtime) closeScratch() error {
	if r.scratch == nil {
		return nil
	}
	return r.scratch.Close()
}

func scratchEnv(env []string, dir string) []string {
	base := env
	if base == nil {
		base = os.Environ()
	}
	keys := map[string]bool{"TMPDIR": true, "TMP": true, "TEMP": true}
	out := make([]string, 0, len(base)+len(keys))
	for _, entry := range base {
		key := entry
		if before, _, ok := strings.Cut(entry, "="); ok {
			key = before
		}
		if keys[key] {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir)
}

func New(ctx context.Context, opts Options) (*Runtime, error) {
	if opts.CancelGrace <= 0 {
		opts.CancelGrace = DefaultCancelGrace
	}
	if opts.PermissionTimeout <= 0 {
		opts.PermissionTimeout = DefaultPermissionTimeout
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = DefaultInitTimeout
	}
	ctx, cancel := context.WithCancel(ctx)
	r := &Runtime{
		bus:         pubsub.New[Event](opts.Buffer),
		cancelGrace: opts.CancelGrace,
		logger:      opts.Logger,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		sessions:    make(map[string]*Session),
	}
	r.perms = newPermissionBroker(opts.PermissionTimeout, ctx.Done(), r.emit)
	r.SetPolicy(opts.Policy)
	env := opts.Env
	if opts.ScratchDir != "" {
		dir, err := scratch.New(opts.ScratchDir)
		if err != nil {
			cancel()
			return nil, err
		}
		r.scratch = dir
		env = scratchEnv(env, dir.Path())
	}
	handlers := acp.ClientHandlers{
		Permission: r.handlePermission,
		Update:     r.handleUpdate,
		Steering:   r.handleSteering,
	}
	if opts.FileSystem {
		handlers.Read = r.readTextFile
		handlers.Write = r.writeTextFile
	}
	proc, err := acp.Spawn(ctx, acp.Config{
		Path:      opts.Path,
		Args:      opts.Args,
		RawArgs:   opts.RawArgs,
		Dir:       opts.Dir,
		Env:       env,
		AddDirs:   opts.AddDirs,
		Agent:     opts.Agent,
		GeminiDir: opts.GeminiDir,
		LogFile:   opts.LogFile,
		Handler:   handlers,
		Starter:   opts.Starter,
		Stderr:    opts.Stderr,
	})
	if err != nil {
		cancel()
		return nil, errors.Join(err, r.closeScratch())
	}
	r.proc = proc
	initCtx, initCancel := context.WithTimeout(ctx, opts.InitTimeout)
	defer initCancel()
	capabilities := acp.ClientCapabilities{
		FS: &acp.FileSystemCapabilities{
			ReadTextFile:  opts.FileSystem,
			WriteTextFile: opts.FileSystem,
		},
		Terminal: false,
	}
	info, err := proc.Agent.Initialize(initCtx, acp.InitializeParams{ClientCapabilities: capabilities})
	if err != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cleanupCancel()
		closeErr := proc.Close(cleanupCtx)
		cancel()
		return nil, errors.Join(err, closeErr, r.closeScratch())
	}
	if !info.AgentCapabilities.SystemPromptAppend() {
		r.log(ctx, slog.LevelWarn, "agent: the system prompt append is not advertised; the prompt may be ignored", "agent", info.AgentInfo.Name, "version", info.AgentInfo.Version)
	}
	if opts.ExpectVersion != "" && info.AgentInfo.Version != opts.ExpectVersion {
		r.log(ctx, slog.LevelWarn, "agent: the agy version is unverified", "version", info.AgentInfo.Version, "verified", opts.ExpectVersion)
	}
	r.wg.Go(r.watch)
	return r, nil
}

func (r *Runtime) watch() {
	defer close(r.done)
	r.onExit(r.proc.Wait(r.ctx))
}

func (r *Runtime) onExit(err error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	sessions := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()
	if err == nil {
		err = ErrProcessExited
	}
	for _, s := range sessions {
		s.fail(err)
	}
	r.emit(Event{Type: EventError, Data: ErrorData{Message: err.Error()}})
	if scratchErr := r.closeScratch(); scratchErr != nil {
		r.log(r.ctx, slog.LevelWarn, "agent: scratch cleanup failed", "error", scratchErr)
	}
}

func (r *Runtime) Info() acp.InitializeResult {
	return r.proc.Agent.Info()
}

func (r *Runtime) SetPolicy(policy PermissionPolicy) {
	r.policy.Store(&policy)
}

func (r *Runtime) currentPolicy() PermissionPolicy {
	if policy := r.policy.Load(); policy != nil {
		return *policy
	}
	return nil
}

func (r *Runtime) Subscribe() *Subscription {
	return r.bus.Subscribe()
}

func (r *Runtime) Session(id string) (*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	session := r.sessions[id]
	if session == nil {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	return session, nil
}

func (r *Runtime) Sessions() []*Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	sessions := make([]*Session, 0, len(r.sessions))
	for _, session := range r.sessions {
		sessions = append(sessions, session)
	}
	return sessions
}

func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	sessions := make([]*Session, 0, len(r.sessions))
	for _, session := range r.sessions {
		sessions = append(sessions, session)
	}
	r.mu.Unlock()
	r.perms.close()
	for _, session := range sessions {
		session.release()
	}
	r.cancel()
	err := r.proc.Close(ctx)
	r.bus.Close()
	select {
	case <-r.done:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
	}
	return errors.Join(err, r.closeScratch())
}

func (r *Runtime) emit(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	r.bus.Publish(ev)
}

func (r *Runtime) log(ctx context.Context, level slog.Level, msg string, args ...any) {
	if r.logger == nil {
		return
	}
	r.logger.Log(ctx, level, msg, args...)
}

func (r *Runtime) handleUpdate(_ context.Context, envelope acp.SessionUpdateEnvelope) {
	defer borrowcheck.Guard("session update", envelope.Update.Raw)()
	session, err := r.Session(envelope.SessionID)
	if err != nil {
		r.emit(Event{
			Type:      EventSessionUpdate,
			SessionID: envelope.SessionID,
			Data:      SessionUpdateData{Kind: envelope.Update.Kind, Update: envelope.Update.Raw},
		})
		return
	}
	session.applyUpdate(envelope.Update)
}

func (r *Runtime) handlePermission(ctx context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
	return r.approve(ctx, r.wrapRequest(req))
}

func (r *Runtime) handleSteering(_ context.Context, req acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
	source := r.steering.Load()
	if source == nil || *source == nil {
		return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "steering unsupported"}
	}
	messages := (*source)(req.SessionID)
	if messages == nil {
		messages = []string{}
	}
	return acp.TakeSteeringResult{Messages: messages}, nil
}

func (r *Runtime) wrapRequest(req acp.PermissionRequest) PermissionRequest {
	wrapper := PermissionRequest{SessionID: req.SessionID, Request: req}
	session, err := r.Session(req.SessionID)
	if err != nil {
		return wrapper
	}
	for _, location := range req.ToolCall.Locations {
		if location.Path == "" {
			continue
		}
		resolved, err := session.resolvePath(location.Path)
		if err != nil {
			wrapper.Denied = append(wrapper.Denied, location.Path)
			continue
		}
		wrapper.Paths = append(wrapper.Paths, resolved)
	}
	return wrapper
}

func (r *Runtime) approve(ctx context.Context, req PermissionRequest) (acp.PermissionOutcome, error) {
	if len(req.Request.Options) == 0 {
		return acp.Cancelled(), nil
	}
	requestID := r.perms.requestID()
	decision := Decision{Verdict: VerdictDefer}
	if policy := r.currentPolicy(); policy != nil {
		resolved, err := policy.Decide(ctx, req)
		if err != nil {
			return acp.Cancelled(), err
		}
		decision = resolved
	}
	switch decision.Verdict {
	case VerdictDefer:
		return r.perms.ask(ctx, requestID, req)
	case VerdictAllow, VerdictReject:
		option, err := selectOption(req, decision)
		if err != nil {
			return acp.Cancelled(), err
		}
		r.emit(Event{
			Type:      EventPermissionResolved,
			SessionID: req.SessionID,
			Data: PermissionResolved{
				RequestID: requestID,
				SessionID: req.SessionID,
				OptionID:  option.OptionID,
				Kind:      option.Kind,
			},
		})
		return acp.Selected(option.OptionID), nil
	default:
		return acp.Cancelled(), fmt.Errorf("%w %d", ErrInvalidVerdict, decision.Verdict)
	}
}

func (r *Runtime) RespondPermission(requestID, optionID string) error {
	return r.perms.respond(requestID, optionID)
}
