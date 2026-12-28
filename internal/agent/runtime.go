package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
)

const (
	DefaultCancelGrace       = 10 * time.Second
	DefaultPermissionTimeout = 5 * time.Minute
	DefaultInitTimeout       = 60 * time.Second
	closeTimeout             = 5 * time.Second

	VerifiedAgyVersion = "1.5.30"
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
	ErrVirtualWrite      = errors.New("agent: the path is a workflow virtual file; use workflow_handoff to save run files and read_file to read them")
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
	// CancelGraceNow and PermissionTimeoutNow, when set, are asked each time
	// the value is needed, so a change in the settings applies to a runtime
	// that is already running. A zero answer means the default.
	CancelGraceNow       func() time.Duration
	PermissionTimeoutNow func() time.Duration
	InitTimeout          time.Duration
	ExpectVersion        string
	Logger               *slog.Logger
	// Created is told of each session the agent makes.
	Created func(session string)
	// Resumed is told of each session before the agent opens it again.
	Resumed func(session string)
	// Unused is told, once the agent has exited, of the sessions it created
	// that were never prompted.
	Unused func(sessions []string)
}

type Runtime struct {
	proc *acp.Process
	bus  *pubsub.Bus[Event]

	cancelGrace func() time.Duration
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
	created  func(string)
	resumed  func(string)
	unused   func([]string)
	blank    map[string]struct{} // sessions made here and not prompted yet

	virtualMu sync.RWMutex
	virtual   VirtualFS
	gate      *modelio.Gate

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

// SetGate installs what everything the runtime's sessions hand their model
// passes: system prompts, prompts, steering and files read through the host.
func (r *Runtime) SetGate(gate *modelio.Gate) {
	r.mu.Lock()
	r.gate = gate
	r.mu.Unlock()
}

func (r *Runtime) modelGate() *modelio.Gate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gate
}

// gateBlocks passes the text of a prompt through the gate. The blocks are
// copied only when one changes.
func (r *Runtime) gateBlocks(ctx context.Context, source string, blocks []acp.ContentBlock) []acp.ContentBlock {
	gate := r.modelGate()
	copied := false
	for i := range blocks {
		text := gate.ToModel(ctx, modelio.Input{Source: source, Text: blocks[i].Text})
		if text == blocks[i].Text {
			continue
		}
		if !copied {
			blocks, copied = slices.Clone(blocks), true
		}
		blocks[i].Text = text
	}
	return blocks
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

// durationNow is a duration read when it is needed: from now when it is set,
// else fixed; zero or less means fallback.
func durationNow(now func() time.Duration, fixed, fallback time.Duration) func() time.Duration {
	return func() time.Duration {
		value := fixed
		if now != nil {
			value = now()
		}
		if value <= 0 {
			return fallback
		}
		return value
	}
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
		cancelGrace: durationNow(opts.CancelGraceNow, opts.CancelGrace, DefaultCancelGrace),
		logger:      opts.Logger,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		sessions:    make(map[string]*Session),
		created:     opts.Created,
		resumed:     opts.Resumed,
		unused:      opts.Unused,
		blank:       make(map[string]struct{}),
	}
	r.perms = newPermissionBroker(durationNow(opts.PermissionTimeoutNow, opts.PermissionTimeout, DefaultPermissionTimeout), ctx.Done(), r.emit)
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
	if err == nil {
		err = checkLeadVersion(opts, info.AgentInfo.Version)
	}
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

// SubscribeStream is for active consumers that must receive every text chunk.
func (r *Runtime) SubscribeStream() *Subscription { return r.bus.SubscribeStream() }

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
	r.mu.Lock()
	blank := slices.Collect(maps.Keys(r.blank))
	r.mu.Unlock()
	if r.unused != nil && len(blank) > 0 {
		r.unused(blank)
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
	defer borrow.Guard("session update", envelope.Update.Raw)()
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

func (r *Runtime) handleSteering(ctx context.Context, req acp.TakeSteeringParams) (acp.TakeSteeringResult, error) {
	source := r.steering.Load()
	if source == nil || *source == nil {
		return acp.TakeSteeringResult{}, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "steering unsupported"}
	}
	messages := (*source)(req.SessionID)
	if messages == nil {
		messages = []string{}
	}
	// The agent asks between two steps and waits only seconds, and the messages
	// have left the queue: there is no time for a question.
	gate := r.modelGate()
	for i, text := range messages {
		messages[i] = gate.ToModel(ctx, modelio.Input{Source: "your message", Text: text, Urgent: true})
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

func (r *Runtime) readTextFile(ctx context.Context, req acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
	result, err := r.readFile(req)
	result.Content = r.modelGate().ToModel(ctx, modelio.Input{ToolResult: true, Source: "file " + req.Path, Text: result.Content})
	return result, err
}

func (r *Runtime) readFile(req acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	if fsys := r.virtualFS(); fsys != nil {
		if target, ok := virtualTarget(session, fsys, req.Path); ok {
			data, err := fsys.ReadFile(target)
			if err != nil {
				return acp.ReadTextFileResult{}, err
			}
			content := string(data)
			if req.Line != nil || req.Limit != nil {
				content = sliceLines(content, req.Line, req.Limit)
			}
			return acp.ReadTextFileResult{Content: content}, nil
		}
	}
	if path, ok, err := r.scratchTarget(session, req.Path); err != nil {
		return acp.ReadTextFileResult{}, err
	} else if ok {
		return readDiskFile(path, req, nil)
	}
	path, err := session.resolvePath(req.Path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	return readDiskFile(path, req, session.files)
}

func readDiskFile(path string, req acp.ReadTextFileParams, ledger *edit.Ledger) (acp.ReadTextFileResult, error) {
	// Smaller files still need a complete snapshot for a later merge.
	if req.Limit != nil && *req.Limit >= 0 {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > edit.MaxVersionBytes {
			file, err := os.Open(path)
			if err != nil {
				return acp.ReadTextFileResult{}, err
			}

			content, err := readLines(file, req.Line, *req.Limit)
			return acp.ReadTextFileResult{Content: content}, errors.Join(err, file.Close())
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return acp.ReadTextFileResult{}, err
	}
	content := borrow.Own(data)
	ledger.Note(path, content)
	if req.Line != nil || req.Limit != nil {
		content = sliceLines(content, req.Line, req.Limit)
	}
	return acp.ReadTextFileResult{Content: content}, nil
}

func readLines(src io.Reader, line *int, limit int) (string, error) {
	skip := 0
	if line != nil && *line > 1 {
		skip = *line - 1
	}
	reader := bufio.NewReader(src)
	out := base.Buffers.Get()
	defer base.Buffers.Put(out)
	for limit > 0 {
		part, err := reader.ReadSlice('\n')
		if skip == 0 {
			// Keep separators between requested lines, including CR in CRLF.
			if err == nil && limit == 1 {
				part = part[:len(part)-1]
			}
			if _, writeErr := out.Write(part); writeErr != nil {
				return "", writeErr
			}
		}
		switch err {
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			return out.String(), nil
		case nil:
			if skip > 0 {
				skip--
			} else {
				limit--
			}
		default:
			return "", err
		}
	}
	return out.String(), nil
}

func sliceLines(content string, line, limit *int) string {
	count := strings.Count(content, "\n") + 1
	start := 0
	if line != nil && *line > 1 {
		start = *line - 1
	}
	if start > count {
		start = count
	}
	end := count
	if limit != nil && *limit >= 0 && *limit < count-start {
		end = start + *limit
	}
	if start >= end {
		return ""
	}
	if start == 0 && end == count {
		return content
	}
	startOffset := lineStart(content, start)
	endOffset := len(content)
	if end < count {
		endOffset = lineStart(content, end) - 1
	}
	return content[startOffset:endOffset]
}

func lineStart(content string, index int) int {
	offset := 0
	for range index {
		next := strings.IndexByte(content[offset:], '\n')
		if next < 0 {
			return len(content)
		}
		offset += next + 1
	}
	return offset
}

func (r *Runtime) writeTextFile(ctx context.Context, req acp.WriteTextFileParams) error {
	session, err := r.Session(req.SessionID)
	if err != nil {
		return err
	}
	if fsys := r.virtualFS(); fsys != nil {
		if target, ok := virtualTarget(session, fsys, req.Path); ok {
			return fmt.Errorf("%w: %s", ErrVirtualWrite, target)
		}
	}
	if path, ok, err := r.scratchTarget(session, req.Path); err != nil {
		return err
	} else if ok {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(req.Content), 0o600)
	}
	path, err := session.resolvePath(req.Path)
	if err != nil {
		return err
	}
	if gate := r.modelGate(); gate != nil {
		// An unreadable file holds no value a placeholder could stand for.
		current, readErr := os.ReadFile(path)
		if readErr != nil {
			current = nil
		}
		if req.Content, err = gate.FromModel(modelio.Output{Text: req.Content, File: path, Current: borrow.Own(current)}); err != nil {
			return err
		}
	}
	outcome, err := r.approve(ctx, session.writeRequest(path))
	if err != nil {
		return err
	}
	if outcome.Outcome != acp.PermissionSelected {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, path)
	}
	option, ok := acp.FindOption(session.writeOptions(), outcome.OptionID)
	if !ok || !acp.IsAllowKind(option.Kind) {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, path)
	}
	if session.files.Knows(path) {
		current, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			merged, err := session.files.Write(path, req.Path, borrow.Own(current), req.Content)
			if err != nil {
				return err
			}
			req.Content = merged.Text
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, req.Content)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	session.files.Note(path, req.Content)
	return nil
}

func (s *Session) writeOptions() []acp.PermissionOption {
	return []acp.PermissionOption{
		{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
		{OptionID: "reject-once", Name: "Reject once", Kind: acp.PermissionRejectOnce},
	}
}

func (s *Session) writeRequest(path string) PermissionRequest {
	options := s.writeOptions()
	return PermissionRequest{
		SessionID: s.id,
		Request: acp.PermissionRequest{
			SessionID: s.id,
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: fmt.Sprintf("fs-write-%d", s.rt.perms.nextID()),
				Title:      "Write " + path,
				Kind:       acp.ToolKindEdit,
				Status:     acp.ToolStatusPending,
				Locations:  []acp.ToolCallLocation{{Path: path}},
			},
			Options: options,
		},
		Paths: []string{path},
	}
}

func virtualTarget(session *Session, fsys VirtualFS, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(session.cwd, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", false
	}
	if !fsys.Contains(absolute) {
		return "", false
	}
	return absolute, true
}

func (r *Runtime) scratchTarget(session *Session, raw string) (string, bool, error) {
	if r.scratch == nil || raw == "" {
		return "", false, nil
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(session.cwd, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", false, err
	}
	if session.withinWorkspace(absolute) {
		return "", false, nil
	}
	mapped, ok := r.scratch.Map(absolute)
	if !ok {
		return "", false, nil
	}
	resolved, err := fspath.ResolveExisting(mapped)
	if err != nil {
		return "", false, err
	}
	root, err := fspath.ResolveExisting(r.scratch.Path())
	if err != nil {
		return "", false, err
	}
	if !fspath.Within(root, resolved) {
		return "", false, fmt.Errorf("%w: %s", ErrPathDenied, raw)
	}
	return resolved, true, nil
}

func (s *Session) withinWorkspace(path string) bool {
	resolved, err := fspath.ResolveExisting(path)
	if err != nil {
		return false
	}
	for i := -1; i < len(s.addDirs); i++ {
		root := s.cwd
		if i >= 0 {
			root = s.addDirs[i]
		}
		rootAbsolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := fspath.ResolveExisting(rootAbsolute)
		if err != nil {
			continue
		}
		if fspath.Within(rootResolved, resolved) {
			return true
		}
	}
	return false
}

func (s *Session) resolvePath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%w: empty path", ErrPathDenied)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.cwd, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := fspath.ResolveExisting(absolute)
	if err != nil {
		return "", err
	}
	for i := -1; i < len(s.addDirs); i++ {
		root := s.cwd
		if i >= 0 {
			root = s.addDirs[i]
		}
		rootAbsolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := fspath.ResolveExisting(rootAbsolute)
		if err != nil {
			continue
		}
		if fspath.Within(rootResolved, resolved) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrPathDenied, path)
}

// checkLeadVersion refuses an agy that lists the servers a session brings but
// keeps their tools from the model, as 1.5.22 does. Naming the servers in the
// profile gets the tools through, but also those of the process's other
// sessions. Workers have one server of their own, so their profile names it.
func checkLeadVersion(opts Options, version string) error {
	if opts.Agent != AgyAgentName || opts.ExpectVersion == "" || base.CompareVersions(version, VerifiedAgyVersion) >= 0 {
		return nil
	}
	return fmt.Errorf("agy %s does not give the model the tools of its session; update it to %s or newer", version, VerifiedAgyVersion)
}
