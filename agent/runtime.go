package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/pubsub"
)

const (
	DefaultCancelGrace       = 10 * time.Second
	DefaultPermissionTimeout = 5 * time.Minute
	DefaultInitTimeout       = 60 * time.Second
)

var (
	ErrBusy             = errors.New("agent: session busy")
	ErrClosed           = errors.New("agent: closed")
	ErrNotFound         = errors.New("agent: not found")
	ErrPathDenied       = errors.New("agent: path outside workspace")
	ErrInvalidOption    = errors.New("agent: invalid permission option")
	ErrNoOption         = errors.New("agent: no matching permission option")
	ErrPermissionDenied = errors.New("agent: permission denied")
	ErrCancelTimeout    = errors.New("agent: cancel timed out")
)

type Options struct {
	Path              string
	Args              []string
	Dir               string
	Env               []string
	AddDirs           []string
	Starter           acp.Starter
	Stderr            io.Writer
	Policy            PermissionPolicy
	FileSystem        bool
	Buffer            int
	CancelGrace       time.Duration
	PermissionTimeout time.Duration
	InitTimeout       time.Duration
	Logger            *slog.Logger
}

type Runtime struct {
	proc *acp.Process
	bus  *pubsub.Bus[Event]

	policy            PermissionPolicy
	cancelGrace       time.Duration
	permissionTimeout time.Duration
	logger            *slog.Logger
	ctx               context.Context
	cancel            context.CancelFunc
	seq               atomic.Uint64

	mu       sync.Mutex
	sessions map[string]*Session
	pending  map[string]*pendingPermission
	closed   bool
}

type pendingPermission struct {
	id        string
	sessionID string
	options   []acp.PermissionOption
	ch        chan acp.PermissionOutcome
}

func New(opts Options) (*Runtime, error) {
	if opts.CancelGrace <= 0 {
		opts.CancelGrace = DefaultCancelGrace
	}
	if opts.PermissionTimeout <= 0 {
		opts.PermissionTimeout = DefaultPermissionTimeout
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = DefaultInitTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runtime{
		bus:               pubsub.New[Event](opts.Buffer),
		policy:            opts.Policy,
		cancelGrace:       opts.CancelGrace,
		permissionTimeout: opts.PermissionTimeout,
		logger:            opts.Logger,
		ctx:               ctx,
		cancel:            cancel,
		sessions:          make(map[string]*Session),
		pending:           make(map[string]*pendingPermission),
	}
	handlers := acp.ClientHandlers{
		Permission: r.handlePermission,
		Update:     r.handleUpdate,
	}
	if opts.FileSystem {
		handlers.Read = r.readTextFile
		handlers.Write = r.writeTextFile
	}
	proc, err := acp.Spawn(ctx, acp.Config{
		Path:    opts.Path,
		Args:    opts.Args,
		Dir:     opts.Dir,
		Env:     opts.Env,
		AddDirs: opts.AddDirs,
		Handler: handlers,
		Starter: opts.Starter,
		Stderr:  opts.Stderr,
	})
	if err != nil {
		cancel()
		return nil, err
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
	if _, err := proc.Agent.Initialize(initCtx, acp.InitializeParams{ClientCapabilities: capabilities}); err != nil {
		proc.Close()
		cancel()
		return nil, err
	}
	go r.watch()
	return r, nil
}

func (r *Runtime) watch() {
	r.onExit(r.proc.Wait())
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
		err = fmt.Errorf("agent: process exited")
	}
	for _, s := range sessions {
		s.fail(err)
	}
	r.emit(Event{Type: EventError, Data: ErrorData{Message: err.Error()}})
}

func (r *Runtime) Info() acp.InitializeResult {
	return r.proc.Agent.Info()
}

func (r *Runtime) SetPolicy(policy PermissionPolicy) {
	r.mu.Lock()
	r.policy = policy
	r.mu.Unlock()
}

func (r *Runtime) currentPolicy() PermissionPolicy {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.policy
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

func (r *Runtime) Close() error {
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
	pending := r.pending
	r.pending = make(map[string]*pendingPermission)
	r.mu.Unlock()
	for _, p := range pending {
		r.resolve(p, acp.Cancelled())
	}
	for _, session := range sessions {
		session.release()
	}
	r.cancel()
	err := r.proc.Close()
	r.bus.Close()
	return err
}

func (r *Runtime) emit(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	r.bus.Publish(ev)
}

func (r *Runtime) log(level slog.Level, msg string, args ...any) {
	if r.logger == nil {
		return
	}
	r.logger.Log(context.Background(), level, msg, args...)
}

func (r *Runtime) handleUpdate(_ context.Context, envelope acp.SessionUpdateEnvelope) {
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
	requestID := fmt.Sprintf("perm-%d", r.seq.Add(1))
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
		return r.askFrontend(ctx, requestID, req)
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
		return acp.Cancelled(), fmt.Errorf("agent: invalid verdict %d", decision.Verdict)
	}
}

func (r *Runtime) askFrontend(ctx context.Context, requestID string, req PermissionRequest) (acp.PermissionOutcome, error) {
	pending := &pendingPermission{
		id:        requestID,
		sessionID: req.SessionID,
		options:   req.Request.Options,
		ch:        make(chan acp.PermissionOutcome, 1),
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return acp.Cancelled(), ErrClosed
	}
	r.pending[requestID] = pending
	r.mu.Unlock()
	r.emit(Event{
		Type:      EventPermissionRequest,
		SessionID: req.SessionID,
		Data: PermissionPrompt{
			RequestID: requestID,
			SessionID: req.SessionID,
			ToolCall:  req.Request.ToolCall,
			Options:   req.Request.Options,
		},
	})
	timer := time.NewTimer(r.permissionTimeout)
	defer timer.Stop()
	select {
	case outcome := <-pending.ch:
		return outcome, nil
	case <-timer.C:
		r.forgetPermission(requestID)
		option, ok := req.Request.RejectOption()
		if !ok {
			r.resolve(pending, acp.Cancelled())
			return acp.Cancelled(), nil
		}
		outcome := acp.Selected(option.OptionID)
		r.resolve(pending, outcome)
		return outcome, nil
	case <-ctx.Done():
		r.forgetPermission(requestID)
		return acp.Cancelled(), ctx.Err()
	case <-r.ctx.Done():
		r.forgetPermission(requestID)
		return acp.Cancelled(), ErrClosed
	}
}

func (r *Runtime) RespondPermission(requestID, optionID string) error {
	r.mu.Lock()
	pending := r.pending[requestID]
	if pending == nil {
		r.mu.Unlock()
		return fmt.Errorf("%w: permission request %s", ErrNotFound, requestID)
	}
	if optionID != "" {
		if _, ok := findOption(pending.options, optionID); !ok {
			r.mu.Unlock()
			return fmt.Errorf("%w: %s", ErrInvalidOption, optionID)
		}
	}
	delete(r.pending, requestID)
	r.mu.Unlock()
	outcome := acp.Cancelled()
	if optionID != "" {
		outcome = acp.Selected(optionID)
	}
	r.resolve(pending, outcome)
	return nil
}

func (r *Runtime) forgetPermission(requestID string) {
	r.mu.Lock()
	delete(r.pending, requestID)
	r.mu.Unlock()
}

func (r *Runtime) resolveSessionPermissions(sessionID string) {
	r.mu.Lock()
	var resolved []*pendingPermission
	for id, pending := range r.pending {
		if pending.sessionID != sessionID {
			continue
		}
		delete(r.pending, id)
		resolved = append(resolved, pending)
	}
	r.mu.Unlock()
	for _, pending := range resolved {
		r.resolve(pending, acp.Cancelled())
	}
}

func (r *Runtime) resolve(pending *pendingPermission, outcome acp.PermissionOutcome) {
	data := PermissionResolved{
		RequestID: pending.id,
		SessionID: pending.sessionID,
		OptionID:  outcome.OptionID,
		Cancelled: outcome.OptionID == "",
	}
	if option, ok := findOption(pending.options, outcome.OptionID); ok {
		data.Kind = option.Kind
	}
	r.emit(Event{Type: EventPermissionResolved, SessionID: pending.sessionID, Data: data})
	select {
	case pending.ch <- outcome:
	default:
	}
}

func findOption(options []acp.PermissionOption, optionID string) (acp.PermissionOption, bool) {
	if optionID == "" {
		return acp.PermissionOption{}, false
	}
	for _, option := range options {
		if option.OptionID == optionID {
			return option, true
		}
	}
	return acp.PermissionOption{}, false
}
