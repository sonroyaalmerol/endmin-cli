package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	snrymwp "github.com/sonroyaalmerol/snry-ai-logic"
	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

const (
	DefaultUITimeout = 5 * time.Minute
	DefaultTimeout   = 30 * time.Second

	BridgeTokenEnv   = "SNRY_AGY_BRIDGE_TOKEN"
	BridgeServerURL  = "mwp"
	BridgeSocketArg  = "--socket"
	BridgeSubcommand = "mcp-bridge"

	SystemPromptAsset = "adapters/agy/rules/mwp.md"
	ContractsAsset    = "workflows/mwp"

	ProviderName = "Antigravity"
)

var (
	ErrNoAgentDir    = errors.New("workflow: agent directory is required")
	ErrNoRuntime     = errors.New("workflow: agent runtime is required")
	ErrEmptyTask     = errors.New("workflow: the task must not be empty")
	ErrUnsupported   = errors.New("workflow: model completion and API keys are not available; agy runs the model")
	ErrUIRequest     = errors.New("workflow: ui request not found")
	ErrBridgeToken   = errors.New("workflow: bridge token mismatch")
	ErrUnknownTool   = errors.New("workflow: unknown bridge tool")
	ErrInactiveTool  = errors.New("workflow: tool is not active in the current stage")
	ErrPolicyReject  = errors.New("workflow: the stage policy rejected the call")
	ErrSessionAbsent = errors.New("workflow: no agent session is open")
)

var commandNames = map[string]bool{
	mwp.CmdMWP:         true,
	mwp.CmdMWPBegin:    true,
	mwp.CmdMWPNext:     true,
	mwp.CmdMWPPause:    true,
	mwp.CmdMWPContinue: true,
	mwp.CmdMWPOverride: true,
}

type BridgeCommand struct {
	Path string
	Args []string
	Env  []string
}

type Event struct {
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}

type EventSink func(Event)

type Options struct {
	AgentDir        string
	Cwd             string
	AddDirs         []string
	Model           string
	Effort          string
	SystemPrompt    string
	BridgeCommand   BridgeCommand
	HasUI           bool
	UITimeout       time.Duration
	BypassToolGuard bool
	Logger          *slog.Logger
	Events          EventSink
	Policies        []agent.PermissionPolicy
	Runner          mwp.Runner
	Doer            mwp.Doer
	Endpoints       mwp.Endpoints
	Models          mwp.ModelConfig
}

type State struct {
	SessionID string `json:"sessionId,omitempty"`
	Stage     int    `json:"stage"`
	StageName string `json:"stageName,omitempty"`
	Live      bool   `json:"live"`
	Idle      bool   `json:"idle"`
	Queue     int    `json:"queue"`
	Mode      string `json:"mode,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
}

type queueItem struct {
	command    string
	args       string
	text       string
	steer      bool
	governance bool
}

type uiAnswer struct {
	value string
	ok    bool
}

type Host struct {
	rt     *agent.Runtime
	engine *mwp.Engine
	opts   Options
	log    *slog.Logger
	sub    *agent.Subscription

	addDirs      []string
	systemPrompt string

	driverCtx    context.Context
	driverCancel context.CancelFunc
	driverDone   chan struct{}
	wake         chan struct{}

	mu         sync.Mutex
	queue      []queueItem
	prompting  bool
	idle       chan struct{}
	closed     bool
	aborted    bool
	terminate  bool
	violation  bool
	lastStop   string
	sent       []string
	governance []string
	notice     string
	guardHits  int
	active     *agent.Session

	sessMu  sync.Mutex
	sess    *agent.Session
	entries []mwp.Entry
	stage   int
	live    bool
	mode    string
	model   string
	effort  string

	toolsMu     sync.Mutex
	all         []string
	activeTools []string

	uiMu   sync.Mutex
	uiSeq  atomic.Uint64
	uiWait map[string]chan uiAnswer

	permMu   sync.Mutex
	permSeen map[string]struct{}

	bridge *bridge
	now    func() time.Time
}

var (
	_ mwp.Host               = (*Host)(nil)
	_ mwp.UI                 = (*Host)(nil)
	_ mwp.Session            = (*Host)(nil)
	_ mwp.Models             = (*Host)(nil)
	_ mwp.Tools              = (*Host)(nil)
	_ mwp.Env                = (*Host)(nil)
	_ agent.PermissionPolicy = (*StagePolicy)(nil)
)

func New(ctx context.Context, rt *agent.Runtime, opts Options) (*Host, error) {
	if rt == nil {
		return nil, ErrNoRuntime
	}
	opts.AgentDir = strings.TrimSpace(opts.AgentDir)
	if opts.AgentDir == "" {
		return nil, ErrNoAgentDir
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Cwd == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		opts.Cwd = cwd
	}
	cwd, err := filepath.Abs(opts.Cwd)
	if err != nil {
		return nil, err
	}
	opts.Cwd = cwd
	agentDir, err := filepath.Abs(opts.AgentDir)
	if err != nil {
		return nil, err
	}
	opts.AgentDir = agentDir
	if opts.UITimeout <= 0 {
		opts.UITimeout = DefaultUITimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if reflect.DeepEqual(opts.Models, mwp.ModelConfig{}) {
		models, err := mwp.Load(opts.AgentDir, nil)
		if err != nil {
			return nil, err
		}
		opts.Models = models
	}
	if opts.BridgeCommand.Path == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		opts.BridgeCommand.Path = exe
		opts.BridgeCommand.Args = []string{BridgeSubcommand}
	}
	host := &Host{
		rt:           rt,
		opts:         opts,
		log:          opts.Logger,
		addDirs:      normalizeDirs(append(append([]string{}, opts.AddDirs...), opts.AgentDir)),
		systemPrompt: opts.SystemPrompt,
		wake:         make(chan struct{}, 1),
		driverDone:   make(chan struct{}),
		idle:         closedChannel(),
		uiWait:       map[string]chan uiAnswer{},
		permSeen:     map[string]struct{}{},
		now:          time.Now,
		model:        opts.Model,
		effort:       opts.Effort,
		mode:         ModeDefault,
	}
	if host.systemPrompt == "" {
		if data, err := fs.ReadFile(snrymwp.Files(), SystemPromptAsset); err == nil {
			host.systemPrompt = string(data)
		}
	}
	if err := installContracts(opts.AgentDir); err != nil {
		host.log.Warn("workflow: install contracts", "error", err)
	}
	desc := mwp.Describe(opts.Models)
	host.all, host.activeTools = toolSets(desc)
	host.bridge, err = newBridge(ctx, host)
	if err != nil {
		return nil, err
	}
	host.engine = mwp.New(host, opts.Runner, opts.Doer, mwp.Config{
		AgentDir:  opts.AgentDir,
		Endpoints: opts.Endpoints,
		Models:    opts.Models,
	})
	rt.SetPolicy(agent.NewChain(append([]agent.PermissionPolicy{&StagePolicy{host: host}}, opts.Policies...)...))
	if _, err := host.NewSession(ctx, mwp.NewSessionSpec{}); err != nil {
		host.bridge.close()
		return nil, err
	}
	host.sub = rt.Subscribe()
	host.driverCtx, host.driverCancel = context.WithCancel(ctx)
	go host.watch(host.sub)
	go host.drive(host.driverCtx)
	return host, nil
}

func closedChannel() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func normalizeDirs(dirs []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			continue
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		out = append(out, abs)
	}
	return out
}

func installContracts(agentDir string) error {
	files := snrymwp.Files()
	return fs.WalkDir(files, ContractsAsset, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, ContractsAsset)
		target := filepath.Join(agentDir, filepath.FromSlash(ContractsAsset+rel))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if _, err := os.Stat(target); err == nil {
			return nil
		}
		data, err := fs.ReadFile(files, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func randomToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (h *Host) emit(kind, sessionID string, data any) {
	if h.opts.Events == nil {
		return
	}
	h.opts.Events(Event{Type: kind, SessionID: sessionID, Time: h.now(), Data: data})
}

func (h *Host) describe() mwp.Description {
	return h.engine.Describe()
}

func (h *Host) UI() mwp.UI           { return h }
func (h *Host) Session() mwp.Session { return h }
func (h *Host) Models() mwp.Models   { return h }
func (h *Host) Tools() mwp.Tools     { return h }
func (h *Host) Env() mwp.Env         { return h }

func (h *Host) Engine() *mwp.Engine {
	return h.engine
}

func (h *Host) Start(task string) error {
	text := strings.TrimSpace(task)
	if text == "" {
		return ErrEmptyTask
	}
	h.enqueue(queueItem{command: mwp.CmdMWP, args: text})
	return nil
}

func (h *Host) Input(text, deliverAs string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	res := h.engine.OnInput(context.Background(), mwp.InputEvent{Text: text, Source: "rpc"})
	switch res.Action {
	case mwp.InputHandled:
		if res.SendAfter != nil {
			h.SendUserMessage(res.SendAfter.Text, res.SendAfter.Opts)
		}
	case mwp.InputTransform:
		opts := mwp.SendOpts{DeliverAs: deliverAs}
		if res.SendAfter != nil {
			opts = res.SendAfter.Opts
		}
		h.SendUserMessage(res.Text, opts)
	default:
		h.SendUserMessage(text, mwp.SendOpts{DeliverAs: deliverAs})
	}
	return nil
}

func (h *Host) Abort(ctx context.Context) error {
	h.mu.Lock()
	h.queue = nil
	session := h.active
	prompting := h.prompting
	if prompting {
		h.aborted = true
	}
	h.mu.Unlock()
	if !prompting || session == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return session.Cancel(ctx)
}

func (h *Host) RespondUI(id, value string, ok bool) error {
	h.uiMu.Lock()
	waiter := h.uiWait[id]
	delete(h.uiWait, id)
	h.uiMu.Unlock()
	if waiter == nil {
		return fmt.Errorf("%w: %s", ErrUIRequest, id)
	}
	select {
	case waiter <- uiAnswer{value: value, ok: ok}:
	default:
	}
	return nil
}

func (h *Host) State() State {
	h.sessMu.Lock()
	state := State{
		Stage:  h.stage,
		Live:   h.live,
		Mode:   h.mode,
		Model:  h.model,
		Effort: h.effort,
	}
	if h.sess != nil {
		state.SessionID = h.sess.ID()
	}
	state.StageName = stageLabel(h.stage, h.live)
	h.sessMu.Unlock()
	h.mu.Lock()
	state.Idle = !h.prompting
	state.Queue = len(h.queue)
	h.mu.Unlock()
	return state
}

func (h *Host) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.queue = nil
	h.mu.Unlock()
	if h.driverCancel != nil {
		h.driverCancel()
	}
	if h.sub != nil {
		h.sub.Unsubscribe()
	}
	if h.bridge != nil {
		h.bridge.close()
	}
	select {
	case <-h.driverDone:
	case <-time.After(DefaultTimeout):
	}
	return nil
}

func (h *Host) enqueue(item queueItem) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if !item.governance && !item.steer {
		h.queue = append(h.queue, item)
	} else {
		h.queue = append([]queueItem{item}, h.queue...)
	}
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *Host) dropQueue() {
	h.mu.Lock()
	h.queue = nil
	h.mu.Unlock()
}

func (h *Host) next() (queueItem, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return queueItem{}, false
	}
	item := h.queue[0]
	h.queue[0] = queueItem{}
	h.queue = h.queue[1:]
	return item, true
}

func (h *Host) drive(ctx context.Context) {
	defer close(h.driverDone)
	for {
		item, ok := h.next()
		if !ok {
			select {
			case <-h.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		if err := h.run(ctx, item); err != nil {
			h.log.Debug("workflow: driver", "error", err)
			h.emit("error", h.SessionID(), map[string]any{"message": err.Error()})
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (h *Host) run(ctx context.Context, item queueItem) error {
	if item.command == "" {
		if name, args, ok := parseCommand(item.text); ok {
			item.command = name
			item.args = args
		}
	}
	if item.command != "" {
		before := h.SessionID()
		err := h.engine.RunCommand(ctx, item.command, item.args)
		if after := h.SessionID(); after != before {
			h.engine.OnSessionStart(ctx)
		}
		return err
	}
	return h.turn(ctx, item.text)
}

func (h *Host) turn(ctx context.Context, text string) error {
	session, err := h.currentSession()
	if err != nil {
		return err
	}
	h.beginPrompt(session)
	stop, promptErr := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(text)})

	terminate := h.takeFlag(&h.terminate)
	violation := h.takeFlag(&h.violation)
	aborted := h.takeFlag(&h.aborted)
	h.reviewGuard(violation)
	message := session.ErrorMessage()
	reason := mapStop(stop, promptErr, message, terminate, violation)
	h.setLastStop(reason)
	h.endPrompt()
	if promptErr != nil {
		message = promptErr.Error()
	}
	h.engine.OnAgentEnd(ctx, mwp.AgentEndEvent{LastAssistant: mwp.AssistantMessage{StopReason: reason, ErrorMessage: message}})
	h.enqueueNotice(ctx)
	if ctx.Err() == nil && !h.hasPendingPrompt() {
		h.engine.OnAgentSettled(ctx, mwp.SettledEvent{Aborted: aborted})
	}
	return nil
}

func (h *Host) beginPrompt(session *agent.Session) {
	h.mu.Lock()
	h.prompting = true
	h.active = session
	h.idle = make(chan struct{})
	h.mu.Unlock()
}

func (h *Host) endPrompt() {
	h.mu.Lock()
	if h.prompting {
		close(h.idle)
	}
	h.prompting = false
	h.active = nil
	h.mu.Unlock()
}

func (h *Host) takeFlag(flag *bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	value := *flag
	*flag = false
	return value
}

func (h *Host) setViolation() {
	h.mu.Lock()
	h.violation = true
	h.mu.Unlock()
}

func (h *Host) setTerminate() {
	h.mu.Lock()
	h.terminate = true
	h.mu.Unlock()
}

func (h *Host) setLastStop(reason string) {
	h.mu.Lock()
	h.lastStop = reason
	h.mu.Unlock()
}

func (h *Host) cancelActive() error {
	h.mu.Lock()
	session := h.active
	prompting := h.prompting
	h.mu.Unlock()
	if !prompting || session == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultTimeout)
	defer cancel()
	return session.Cancel(ctx)
}

func mapStop(stop acp.StopReason, err error, message string, terminate, violation bool) string {
	switch {
	case err != nil:
		return mwp.StopReasonError
	case violation:
		return mwp.StopReasonError
	case message != "":
		return mwp.StopReasonError
	}
	switch stop {
	case acp.StopCancelled:
		if terminate {
			return "stop"
		}
		return mwp.StopReasonAborted
	case acp.StopMaxTokens, acp.StopMaxTurnRequests:
		return "length"
	case acp.StopRefusal:
		return mwp.StopReasonError
	}
	return "stop"
}

func (h *Host) setEntries(entries []mwp.Entry) (int, bool) {
	stage, live := stageOf(entries)
	h.sessMu.Lock()
	h.entries = append([]mwp.Entry(nil), entries...)
	h.stage = stage
	h.live = live
	h.mode = modeForStage(stage, live)
	h.sessMu.Unlock()
	h.emit("stage_update", h.SessionID(), map[string]any{"stage": stage, "name": stageLabel(stage, live), "live": live})
	return stage, live
}

func (h *Host) swapSession(session *agent.Session) *agent.Session {
	h.sessMu.Lock()
	prev := h.sess
	h.sess = session
	if session != nil {
		if models := session.Models(); models != nil && models.CurrentModelID != "" {
			h.model = models.CurrentModelID
		}
		h.mode = session.Mode()
	}
	h.sessMu.Unlock()
	return prev
}

func (h *Host) currentSession() (*agent.Session, error) {
	h.sessMu.Lock()
	session := h.sess
	h.sessMu.Unlock()
	if session == nil {
		return nil, ErrSessionAbsent
	}
	return session, nil
}

func (h *Host) desiredModel() string {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	return h.model
}

func (h *Host) desiredEffort() string {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	return h.effort
}

func (h *Host) paths() (string, []string) {
	return h.opts.Cwd, append([]string(nil), h.addDirs...)
}

func (h *Host) markPermission(callID string) {
	if callID == "" {
		return
	}
	h.permMu.Lock()
	h.permSeen[callID] = struct{}{}
	h.permMu.Unlock()
}

func (h *Host) permissionSeen(callID string) bool {
	h.permMu.Lock()
	defer h.permMu.Unlock()
	_, ok := h.permSeen[callID]
	return ok
}

func decodeInput(raw json.RawMessage) (map[string]any, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, nil
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
		return nil, err
	}
	if input == nil {
		return map[string]any{}, nil
	}
	return input, nil
}
