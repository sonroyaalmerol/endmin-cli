package workflow

import (
	"bytes"
	"context"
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
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/agyagent"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/assets"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/llm"
	"github.com/sonroyaalmerol/snry-agy/internal/pathguard"
	"github.com/sonroyaalmerol/snry-agy/internal/web"
)

const (
	defaultUITimeout = 5 * time.Minute
	defaultTimeout   = 30 * time.Second

	BridgeTokenEnv   = "SNRY_AGY_BRIDGE_TOKEN"
	BridgeServerURL  = "mwp"
	BridgeSocketArg  = "--socket"
	BridgeSubcommand = "mcp-bridge"

	SystemPromptAsset = "adapters/agy/rules/mwp.md"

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
	ErrAgentDirPath  = errors.New("workflow: the path is inside the harness agent directory")
	ErrNoWorkspace   = errors.New("workflow: the cwd workspace tools are unavailable; the custom agent cannot advertise them")
	ErrNilContext    = errors.New("workflow: nil context")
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
	Type      EventType `json:"type"`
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
	AgentProfile    *agyagent.Profile
	Logger          *slog.Logger
	Events          EventSink
	Policies        []agent.PermissionPolicy
	Runner          mwp.Runner
	Doer            mwp.Doer
	Endpoints       mwp.Endpoints
	Models          mwp.ModelConfig
	Web             *web.Client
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
	workspaces   []workspaceSet
	agentRoot    string

	driverCtx    context.Context
	driverCancel context.CancelFunc
	driverDone   chan struct{}

	queue *runQueue
	sess  *sessionState
	tools *toolState
	ui    *uiWaiters
	perms *permSeen

	passthrough map[string]llm.Tool
	todoMu      sync.Mutex
	todoItems   []todoItem

	bridge *bridge
	now    func() time.Time
	wg     sync.WaitGroup
	goMu   sync.Mutex
	goDone bool

	fallbackWait   time.Duration
	unverifiedOnce sync.Once
	fallbackOnce   sync.Once
}

var (
	_ mwp.Host               = (*Host)(nil)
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
		return nil, ErrNilContext
	}
	cwd, err := pathguard.Cwd(opts.Cwd)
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
		opts.UITimeout = defaultUITimeout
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
		addDirs:      pathguard.NormalizeDirs(append(append([]string{}, opts.AddDirs...), opts.AgentDir)),
		systemPrompt: opts.SystemPrompt,
		agentRoot:    pathguard.ResolveLenient(agentDir),
		driverDone:   make(chan struct{}),
		queue:        &runQueue{wake: make(chan struct{}, 1), idle: closedChannel()},
		sess:         &sessionState{mode: ModeDefault, model: opts.Model, effort: opts.Effort},
		tools:        &toolState{},
		ui:           &uiWaiters{wait: map[string]chan uiAnswer{}},
		perms:        &permSeen{callIDs: map[string]struct{}{}},
		now:          time.Now,
	}
	host.workspaces = newWorkspaceSets(host.log, opts.Cwd, opts.AgentDir, opts.AddDirs)
	if opts.AgentProfile != nil {
		if _, ok := host.cwdWorkspace(); !ok {
			return nil, ErrNoWorkspace
		}
	}
	client := opts.Web
	if client == nil {
		client = web.New()
	}
	host.passthrough = newPassthrough(host, client)
	if host.systemPrompt == "" {
		data, err := fs.ReadFile(assets.Files(), SystemPromptAsset)
		if err != nil {
			host.log.Warn("workflow: system prompt", "error", err)
		} else {
			host.systemPrompt = string(data)
		}
	}
	desc := mwp.Describe(opts.Models)
	host.tools.known, host.tools.active = mwp.ToolSets(desc)
	host.bridge, err = newBridge(ctx, host)
	if err != nil {
		return nil, err
	}
	host.engine = mwp.New(host, opts.Runner, opts.Doer, mwp.Config{
		AgentDir:   opts.AgentDir,
		Endpoints:  opts.Endpoints,
		Models:     opts.Models,
		Classifier: mwp.NewJudge(opts.Models, host, opts.AgentDir),
		Events: func(kind string, data any) {
			host.emit(EventType(kind), host.SessionID(), data)
		},
	})
	if err := host.checkToolCollision(); err != nil {
		return nil, errors.Join(err, host.bridge.close(ctx), host.engine.Close())
	}
	rt.SetPolicy(agent.NewChain(append([]agent.PermissionPolicy{&StagePolicy{host: host}}, opts.Policies...)...))
	rt.SetVirtualFS(host)
	if _, err := host.NewSession(ctx, mwp.NewSessionSpec{}); err != nil {
		return nil, errors.Join(err, host.bridge.close(ctx))
	}
	host.sub = rt.Subscribe()
	host.driverCtx, host.driverCancel = context.WithCancel(ctx)
	host.wg.Go(func() {
		host.watch(host.sub)
	})
	host.wg.Go(func() {
		host.drive(host.driverCtx)
	})
	return host, nil
}

func closedChannel() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func (h *Host) emit(kind EventType, sessionID string, data any) {
	if h.opts.Events == nil {
		return
	}
	h.opts.Events(Event{Type: kind, SessionID: sessionID, Time: h.now(), Data: data})
}

func (h *Host) emitError(sessionID, message string) {
	h.emit(EventError, sessionID, ErrorData{Message: message})
}

func (h *Host) Contains(path string) bool {
	if h.engine == nil {
		return false
	}
	return h.engine.ContainsVirtual(path)
}

func (h *Host) ReadFile(path string) ([]byte, error) {
	if h.engine == nil {
		return nil, ErrNoRuntime
	}
	return h.engine.ReadVirtual(path)
}

func (h *Host) describe() mwp.Description {
	return h.engine.Describe()
}

func (h *Host) Start(task string) error {
	text := strings.TrimSpace(task)
	if text == "" {
		return ErrEmptyTask
	}
	h.enqueue(queueItem{command: mwp.CmdMWP, args: text})
	return nil
}

func (h *Host) Input(ctx context.Context, text, deliverAs string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	res := h.engine.OnInput(ctx, mwp.InputEvent{Text: text, Source: "rpc"})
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
	if ctx == nil {
		return ErrNilContext
	}
	session, prompting := h.queue.abort()
	if !prompting || session == nil {
		return nil
	}
	return session.Cancel(ctx)
}

func (h *Host) RespondUI(id, value string, ok bool) error {
	waiter := h.ui.take(id)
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
	state := h.sess.state()
	state.Idle = h.queue.isIdle()
	state.Queue = h.queue.pending()
	return state
}

func (h *Host) spawn(fn func()) bool {
	h.goMu.Lock()
	defer h.goMu.Unlock()
	if h.goDone {
		return false
	}
	h.wg.Go(fn)
	return true
}

func (h *Host) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	if !h.queue.close() {
		return nil
	}
	h.goMu.Lock()
	h.goDone = true
	h.goMu.Unlock()
	var err error
	if h.driverCancel != nil {
		h.driverCancel()
	}
	if h.sub != nil {
		h.sub.Unsubscribe()
	}
	driverTimer := time.NewTimer(defaultTimeout)
	defer driverTimer.Stop()
	select {
	case <-h.driverDone:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
	case <-driverTimer.C:
		err = errors.Join(err, context.DeadlineExceeded)
	}
	if h.bridge != nil {
		err = errors.Join(err, h.bridge.close(ctx))
	}
	if h.engine != nil {
		err = errors.Join(err, h.engine.Close())
	}
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	wgTimer := time.NewTimer(defaultTimeout)
	defer wgTimer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
	case <-wgTimer.C:
		err = errors.Join(err, context.DeadlineExceeded)
	}
	return err
}

func (h *Host) enqueue(item queueItem) {
	h.queue.push(item)
}

func (h *Host) drive(ctx context.Context) {
	defer close(h.driverDone)
	for {
		item, ok := h.queue.next()
		if !ok {
			select {
			case <-h.queue.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		if err := h.run(ctx, item); err != nil {
			h.log.Debug("workflow: driver", "error", err)
			h.emitError(h.SessionID(), err.Error())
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
	session, err := h.sess.currentSession()
	if err != nil {
		return err
	}
	h.beginPrompt(session)
	stop, promptErr := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(text)})

	terminate := h.queue.takeTerminate()
	violation := h.queue.takeViolation()
	aborted := h.queue.takeAborted()
	h.reviewGuard(violation)
	message := session.ErrorMessage()
	reason := mapStop(stop, promptErr, message, terminate, violation)
	h.queue.setLastStop(reason)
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
	h.queue.beginPrompt(session)
}

func (h *Host) endPrompt() {
	h.queue.endPrompt()
}

func (h *Host) cancelActive() error {
	session, prompting := h.queue.activeState()
	if !prompting || session == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.driverCtx), defaultTimeout)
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
	h.sess.store(entries, stage, live)
	h.emit(EventStageUpdate, h.SessionID(), map[string]any{"stage": stage, "name": stageLabel(stage, live), "live": live})
	return stage, live
}

func (h *Host) paths() (string, []string) {
	return h.opts.Cwd, h.addDirs
}

func (h *Host) markPermission(callID string) {
	if callID == "" {
		return
	}
	h.perms.mark(callID)
}

func (h *Host) permissionSeen(callID string) bool {
	return h.perms.has(callID)
}

func decodeInput(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return map[string]any{}, nil
	}
	var input map[string]any
	if err := json.Unmarshal(trimmed, &input); err != nil {
		return nil, err
	}
	if input == nil {
		return map[string]any{}, nil
	}
	return input, nil
}
