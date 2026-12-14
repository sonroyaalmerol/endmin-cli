package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/assets"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/web"
)

const (
	defaultUITimeout = 5 * time.Minute
	defaultTimeout   = 30 * time.Second

	BridgeTokenEnv   = "ENDMIN_BRIDGE_TOKEN"
	BridgeServerURL  = "workflow"
	BridgeSocketArg  = "--socket"
	BridgeSubcommand = "mcp-bridge"

	SystemPromptAsset = "prompts/endmin.md"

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
	ErrDeliveryMode  = errors.New("workflow: invalid delivery mode")
)

var commandNames = map[string]bool{
	endmin.CmdWorkflow:         true,
	endmin.CmdWorkflowBegin:    true,
	endmin.CmdWorkflowNext:     true,
	endmin.CmdWorkflowPause:    true,
	endmin.CmdWorkflowContinue: true,
	endmin.CmdWorkflowOverride: true,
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
	Pin             string
	Effort          string
	SystemPrompt    string
	BridgeCommand   BridgeCommand
	HasUI           bool
	UITimeout       time.Duration
	BypassToolGuard bool
	AgentProfile    *agyagent.Profile
	// Runtimes starts a runtime per model backend on first use. When it is set
	// the host may be created without a runtime at all, because every model
	// resolves to a runtime the manager starts lazily.
	Runtimes     RuntimeManager
	ProviderName string
	Logger       *slog.Logger
	Events       EventSink
	Policies     []agent.PermissionPolicy
	Runner       endmin.Runner
	Doer         endmin.Doer
	Env          []string
	Models       endmin.ModelConfig
	ModelConfig  func() (endmin.ModelConfig, error)
	Secrets      llm.SecretSource
	Skills       endmin.SkillSource
	Web          *web.Client
	Runnable     failover.Runnable
	// Registry is the single provider registry every model is resolved through.
	// It is handed to the engine (and through it to workers) so api, antigravity
	// and acp models behave identically above the transport.
	Registry     *backend.Registry
	Resume       *Resume
	SteeringMode string
	FollowUpMode string
}

type Resume struct {
	SessionID   string
	Entries     []endmin.Entry
	Interrupted bool
}

type Snapshot struct {
	SessionID string
	Entries   []endmin.Entry
	Stage     int
	Live      bool
	Model     string
	Effort    string
}

type resumeState struct {
	reattached  bool
	interrupted bool
}

type State struct {
	SessionID    string `json:"sessionId,omitempty"`
	Stage        int    `json:"stage"`
	StageName    string `json:"stageName,omitempty"`
	Live         bool   `json:"live"`
	Idle         bool   `json:"idle"`
	Queue        int    `json:"queue"`
	SteeringMode string `json:"steeringMode"`
	FollowUpMode string `json:"followUpMode"`
	Pending      Queue  `json:"pending"`
	Mode         string `json:"mode,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
}

type queueItem struct {
	command    string
	args       string
	text       string
	steer      bool
	governance bool
	resume     bool
	user       bool
	followUp   bool
}

type uiAnswer struct {
	value string
	ok    bool
}

type Host struct {
	runtimesMu   sync.Mutex
	runtimes     map[string]*hostRuntime
	runtimeOrder []string

	engine *endmin.Engine
	opts   Options
	log    *slog.Logger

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

	ledger *failover.Ledger
	resume *resumeState

	passthrough map[string]llm.Tool

	bridge      *bridge
	jobs        jobTable
	callBudget  time.Duration
	maxJobWaits int
	now         func() time.Time
	wg          sync.WaitGroup
	goMu        sync.Mutex
	goDone      bool

	fallbackWait   time.Duration
	unverifiedOnce sync.Once
	fallbackOnce   sync.Once
}

var (
	_ endmin.Host            = (*Host)(nil)
	_ agent.PermissionPolicy = (*StagePolicy)(nil)
)

func New(ctx context.Context, rt *agent.Runtime, opts Options) (*Host, error) {
	if rt == nil && opts.Runtimes == nil {
		return nil, ErrNoRuntime
	}
	opts.AgentDir = strings.TrimSpace(opts.AgentDir)
	if opts.AgentDir == "" {
		return nil, ErrNoAgentDir
	}
	if opts.ProviderName == "" {
		opts.ProviderName = ProviderName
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
	steerMode, err := ParseDeliveryMode(opts.SteeringMode)
	if err != nil {
		return nil, err
	}
	followMode, err := ParseDeliveryMode(opts.FollowUpMode)
	if err != nil {
		return nil, err
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.ModelConfig != nil {
		models, err := opts.ModelConfig()
		if err != nil {
			return nil, err
		}
		opts.Models = models
	} else if reflect.DeepEqual(opts.Models, endmin.ModelConfig{}) {
		models, err := endmin.Load(opts.AgentDir, nil)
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
		runtimes:     make(map[string]*hostRuntime, 2),
		opts:         opts,
		log:          opts.Logger,
		addDirs:      pathguard.NormalizeDirs(append(append([]string{}, opts.AddDirs...), opts.AgentDir)),
		systemPrompt: opts.SystemPrompt,
		agentRoot:    pathguard.ResolveLenient(agentDir),
		driverDone:   make(chan struct{}),
		queue:        &runQueue{wake: make(chan struct{}, 1), idle: closedChannel(), steerMode: steerMode, followMode: followMode},
		sess:         &sessionState{mode: ModeDefault, model: opts.Model, effort: opts.Effort, pin: opts.Pin},
		tools:        &toolState{},
		ui:           &uiWaiters{wait: map[string]chan uiAnswer{}},
		perms:        &permSeen{callIDs: map[string]struct{}{}},
		ledger:       failover.NewLedger(nil),
		now:          time.Now,
	}
	if rt != nil {
		host.runtimes[primaryRuntimeKey] = &hostRuntime{profile: opts.AgentProfile, rt: rt}
		host.runtimeOrder = append(host.runtimeOrder, primaryRuntimeKey)
	}
	host.workspaces = newWorkspaceSets(host.log, opts.Cwd, opts.AgentDir, opts.AddDirs, opts.Models.ShellGuardConfig().Mode, host.outsideReadable)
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
	desc := endmin.Describe(opts.Models)
	host.tools.known, host.tools.active = endmin.ToolSets(desc)
	host.bridge, err = newBridge(ctx, host)
	if err != nil {
		return nil, err
	}
	judge := endmin.NewJudge(opts.Models, host)
	host.engine = endmin.New(host, opts.Runner, opts.Doer, endmin.Config{
		AgentDir:  opts.AgentDir,
		Models:    opts.Models,
		Secrets:   opts.Secrets,
		Skills:    opts.Skills,
		Env:       opts.Env,
		Registry:  opts.Registry,
		Scope:     judge,
		ScopeTurn: judge,
		Events: func(kind string, data any) {
			host.emit(EventType(kind), host.SessionID(), data)
		},
	})
	if err := host.checkToolCollision(); err != nil {
		return nil, errors.Join(err, host.bridge.close(ctx), host.engine.Close())
	}
	if rt != nil {
		host.attach(rt, opts.AgentProfile)
	}
	host.driverCtx, host.driverCancel = context.WithCancel(ctx)
	spec := endmin.NewSessionSpec{}
	if opts.Resume != nil {
		spec.Entries = opts.Resume.Entries
		spec.ResumeID = opts.Resume.SessionID
	}
	reattached := false
	if _, err := host.NewSession(ctx, spec); err != nil {
		if spec.ResumeID == "" {
			return nil, errors.Join(err, host.bridge.close(ctx))
		}
		host.log.Warn("workflow: resume the agent session", "error", err)
		spec.ResumeID = ""
		if _, err := host.NewSession(ctx, spec); err != nil {
			return nil, errors.Join(err, host.bridge.close(ctx))
		}
	} else if spec.ResumeID != "" {
		reattached = true
	}
	if opts.Resume != nil {
		host.resume = &resumeState{reattached: reattached, interrupted: opts.Resume.Interrupted}
	}
	if rt != nil {
		host.subscribe(host.primaryRuntime(), rt)
	}
	host.wg.Go(func() {
		defer errs.Recover(func(err error) { host.emitError(host.SessionID(), err.Error()) })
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

func (h *Host) describe() endmin.Description {
	return h.engine.Describe()
}

func (h *Host) Start(task string) error {
	text := strings.TrimSpace(task)
	if text == "" {
		return ErrEmptyTask
	}
	h.enqueue(queueItem{command: endmin.CmdWorkflow, args: text})
	return nil
}

func (h *Host) Input(ctx context.Context, text, deliverAs string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	res := h.engine.OnInput(ctx, endmin.InputEvent{Text: text, Source: "rpc"})
	switch res.Action {
	case endmin.InputHandled:
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		if res.SendAfter != nil {
			h.sendInput(res.SendAfter.Text, res.SendAfter.Opts, false)
		}
	case endmin.InputTransform:
		opts := endmin.SendOpts{DeliverAs: deliverAs}
		if res.SendAfter != nil {
			opts = res.SendAfter.Opts
		}
		h.sendInput(res.Text, opts, true)
	default:
		h.sendInput(text, endmin.SendOpts{DeliverAs: deliverAs}, true)
	}
	return nil
}

func kindForDeliverAs(deliverAs string) string {
	if deliverAs == endmin.DeliverAsSteer {
		return "steer"
	}
	if deliverAs == "followUp" {
		return "followUp"
	}
	return "prompt"
}

func itemKind(item queueItem) string {
	if item.steer {
		return "steer"
	}
	if item.followUp {
		return "followUp"
	}
	return "prompt"
}

func (h *Host) sendInput(text string, opts endmin.SendOpts, user bool) {
	h.queue.recordSent(text)
	item := queueItem{text: text, steer: opts.DeliverAs == endmin.DeliverAsSteer, user: user, followUp: user && opts.DeliverAs != endmin.DeliverAsSteer}
	if !user {
		h.enqueue(item)
		return
	}
	if h.queue.push(item) {
		h.emitQueue()
	}
}

func (h *Host) emitQueue() {
	h.emit(EventQueueUpdate, h.SessionID(), h.queue.snapshot())
}

func (h *Host) Queue() Queue {
	return h.queue.snapshot()
}

func (h *Host) ClearQueue() Queue {
	removed := h.queue.clearUser()
	h.emitQueue()
	return removed
}

func (h *Host) SetSteeringMode(mode string) error {
	parsed, err := ParseDeliveryMode(mode)
	if err != nil {
		return err
	}
	h.queue.setSteeringMode(parsed)
	return nil
}

func (h *Host) SetFollowUpMode(mode string) error {
	parsed, err := ParseDeliveryMode(mode)
	if err != nil {
		return err
	}
	h.queue.setFollowUpMode(parsed)
	return nil
}

func (h *Host) takeSteering(sessionID string) []string {
	texts := h.queue.takeSteer(sessionID)
	if len(texts) == 0 {
		return nil
	}
	for _, text := range texts {
		h.queue.recordSent(text)
	}
	for _, text := range texts {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: "steer"})
	}
	h.emitQueue()
	return texts
}

func (h *Host) Abort(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	h.cancelJobs()
	session, prompting, removed := h.queue.abort()
	if len(removed) > 0 {
		h.emit(EventQueueRestored, h.SessionID(), queueFromItems(removed))
		h.emitQueue()
	}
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
	steerMode, followMode := h.queue.modes()
	state.SteeringMode = string(steerMode)
	state.FollowUpMode = string(followMode)
	state.Pending = h.queue.snapshot()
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
	err = errors.Join(err, h.closeRuntimes(ctx))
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
		err := h.run(ctx, item)
		h.queue.release()
		if err != nil {
			h.log.Debug("workflow: driver", "error", err)
			h.emitError(h.SessionID(), err.Error())
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (h *Host) run(ctx context.Context, item queueItem) error {
	if item.resume {
		return h.resumeRun(ctx)
	}
	if item.user {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: item.text, Kind: itemKind(item)})
		h.emitQueue()
	}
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
	if session.State() == agent.StateFailed {
		session, err = h.replaceFailedSession(ctx)
		if err != nil {
			return err
		}
	}
	if pending := h.sess.takePendingSwitch(); pending != "" && !h.serves(h.activeRuntime(), pending) {
		session, err = h.switchSession(ctx, pending, "model pin")
		if err != nil {
			h.Notify(LevelWarning, fmt.Sprintf("%s: %s", pending, err))
			return err
		}
		h.queue.setActive(session)
	}
	stage, live := h.sess.stageInfo()
	list := h.primaryList()
	original := text
	h.beginPrompt(session)
	if h.queue.takeAborted() {
		h.endPrompt()
		if ctx.Err() == nil {
			h.engine.OnAgentSettled(ctx, endmin.SettledEvent{Aborted: true})
		}
		return nil
	}
	stop, promptErr := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(text)})
	terminate := h.queue.takeTerminate()
	violation := h.queue.takeViolation()
	aborted := h.queue.takeAborted()
	message := session.ErrorMessage()
	reason := mapStop(stop, promptErr, message, terminate, violation)
	for range list {
		failure := promptErrorText(promptErr, message)
		if !turnFailoverReady(ctx, session, promptErr, reason, failure) {
			break
		}
		kind := failover.ClassifyText(failure)
		current := session.Model()
		h.ledger.Mark(current, kind, 0)
		active := h.activeRuntime()
		var next string
		var ok bool
		if advertisesFallbacks(session) {
			next, ok = h.nextModelWhere(list, current, func(model string) bool { return !h.serves(active, model) })
		} else {
			next, ok = h.nextModel(list, current)
		}
		if !ok {
			break
		}
		prompt := original
		if h.queue.toolCount() > 0 {
			prompt = continuationPrompt
		}
		if !h.serves(active, next) {
			session, err = h.switchSession(ctx, next, failover.Label(kind))
			if err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
			h.queue.setActive(session)
			prompt = h.switchPrompt(original)
			if mid := h.queue.midTurnTexts(); len(mid) > 0 {
				parts := append([]string{prompt}, mid...)
				prompt = strings.Join(parts, "\n\n")
			}
		} else {
			h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s)", stageTitle(stage, live), current, next, failover.Label(kind)))
			if err := h.setTurnModel(ctx, session, next); err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
		}
		stop, promptErr = session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(prompt)})
		terminate = h.queue.takeTerminate()
		violation = h.queue.takeViolation()
		aborted = h.queue.takeAborted() || aborted
		message = session.ErrorMessage()
		reason = mapStop(stop, promptErr, message, terminate, violation)
	}
	h.reviewGuard(violation)
	h.queue.setLastStop(reason)
	h.endPrompt()
	h.enqueueNotice(ctx)
	if ctx.Err() == nil && !h.hasPendingPrompt() {
		h.engine.OnAgentSettled(ctx, endmin.SettledEvent{Aborted: aborted})
	}
	return nil
}

func promptErrorText(promptErr error, message string) string {
	if promptErr != nil {
		return promptErr.Error()
	}
	return message
}

func turnFailoverReady(ctx context.Context, session *agent.Session, promptErr error, reason, failure string) bool {
	if ctx.Err() != nil {
		return false
	}
	if promptErr == nil && reason != endmin.StopReasonError {
		return false
	}
	if session.State() == agent.StateFailed {
		return false
	}
	return failover.ClassifyText(failure) != failover.None
}

func (h *Host) setTurnModel(ctx context.Context, session *agent.Session, model string) error {
	setCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()
	if err := session.SetModel(setCtx, model); err != nil {
		return err
	}
	h.sess.setModel(model)
	h.emit(EventModelUpdate, session.ID(), map[string]any{"model": model})
	return nil
}

func (h *Host) beginPrompt(session *agent.Session) {
	h.queue.beginPrompt(session)
}

func (h *Host) switchSession(ctx context.Context, next, reason string) (*agent.Session, error) {
	current, err := h.sess.currentSession()
	if err != nil {
		return nil, err
	}
	stage, live := h.sess.stageInfo()
	from := current.Model()
	hr, err := h.prepareRuntime(ctx, next)
	if err != nil {
		return nil, err
	}
	h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s; moving to the %s driver)", stageTitle(stage, live), from, next, reason, hr.label()))
	h.sess.setForceFirst(next)
	previous := current.ID()
	if _, err := h.NewSession(ctx, endmin.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, err
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

func (h *Host) switchPrompt(original string) string {
	kickoff := h.sess.kickoffText()
	parts := make([]string, 0, 3)
	if kickoff != "" {
		parts = append(parts, kickoff)
	}
	parts = append(parts, continuationPrompt)
	if original != "" && original != kickoff && original != continuationPrompt {
		parts = append(parts, original)
	}
	return strings.Join(parts, "\n\n")
}

func (h *Host) replaceFailedSession(ctx context.Context) (*agent.Session, error) {
	previous := h.SessionID()
	h.emitError(previous, "previous session ended after cancel timeout; continuing in a new session")
	if _, err := h.NewSession(ctx, endmin.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, fmt.Errorf("session ended after cancel timeout; start a new run: %w", err)
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

func (h *Host) sessionReplaced(ctx context.Context, previous string) {
	if h.engine != nil {
		h.engine.OnSessionReplaced(ctx, previous)
	}
}

func (h *Host) endPrompt() {
	h.cancelJobs()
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
		return endmin.StopReasonError
	case violation:
		return endmin.StopReasonError
	case message != "":
		return endmin.StopReasonError
	}
	switch stop {
	case acp.StopCancelled:
		if terminate {
			return "stop"
		}
		return endmin.StopReasonAborted
	case acp.StopMaxTokens, acp.StopMaxTurnRequests:
		return "length"
	case acp.StopRefusal:
		return endmin.StopReasonError
	}
	return "stop"
}

func (h *Host) setEntries(entries []endmin.Entry) (int, bool) {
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

func Commands() []string {
	return slices.Sorted(maps.Keys(commandNames))
}
