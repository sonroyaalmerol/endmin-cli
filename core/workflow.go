package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/learning"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	// defaultUITimeout is long because a question waits for a person who may
	// be away; giving up early would read as a refusal they never made.
	defaultUITimeout = time.Hour
	defaultTimeout   = 30 * time.Second

	BridgeTokenEnv   = "ENDMIN_BRIDGE_TOKEN"
	BridgeServerURL  = "workflow"
	BridgeSocketArg  = "--socket"
	BridgeSubcommand = "mcp-bridge"

	ProviderName = "Antigravity"
)

var (
	ErrNoAgentDir    = errors.New("workflow: agent directory is required")
	ErrNoRuntime     = errors.New("workflow: agent runtime is required")
	ErrEmptyTask     = errors.New("the task must not be empty")
	ErrUnsupported   = errors.New("workflow: model completion and API keys are not available; agy runs the model")
	ErrUIRequest     = errors.New("workflow: ui request not found")
	ErrBridgeToken   = errors.New("workflow: bridge token mismatch")
	ErrUnknownTool   = errors.New("workflow: unknown bridge tool")
	ErrInactiveTool  = errors.New("workflow: tool is not active in the current stage")
	ErrPolicyReject  = errors.New("workflow: the stage policy rejected the call")
	ErrSessionAbsent = errors.New("workflow: no agent session is open")
	ErrAgentDirPath  = errors.New("workflow: the path is inside the harness agent directory")
	ErrNoWorkspace   = errors.New("workflow: the cwd workspace tools are unavailable; the custom agent cannot advertise them")
	ErrDeliveryMode  = errors.New("workflow: invalid delivery mode")
)

var commandNames = map[string]bool{
	coding.CmdWorkflow:      true,
	coding.CmdWorkflowBegin: true,
	coding.CmdWorkflowNext:  true,
	CmdSwitchWorkflow:       true,
	CmdSecrets:              true,
	CmdInstructions:         true,
	CmdSkills:               true,
	CmdMemory:               true,
	CmdUndo:                 true,
	CmdRedo:                 true,
	CmdChanges:              true,
	CmdAway:                 true,
	CmdGitInit:              true,
	worker.LogsCommand:      true,
}

type BridgeCommand struct {
	Path string
	Args []string
	Env  []string
}

type HostEvent struct {
	Type      agent.EventType `json:"type"`
	SessionID string          `json:"sessionId,omitempty"`
	Time      time.Time       `json:"time"`
	Data      any             `json:"data,omitempty"`
}

type EventSink func(HostEvent)

type Options struct {
	// Previews shows the user what the session builds; nil shows nothing.
	Previews preview.ForRun
	// GitHub is GitHub as the user; nil reaches none.
	GitHub   adapter.GitHub
	AgentDir string
	Cwd      string
	AddDirs  []string
	// AddDirsNow, when set, are the directories of the add_dirs setting as it
	// is now; they join AddDirs.
	AddDirsNow    func() []string
	Model         string
	Pin           string
	Effort        string
	SystemPrompt  string
	BridgeCommand BridgeCommand
	// AwayRisk is the afk.risk setting; nil means its default.
	AwayRisk func() string
	// Setting reads any setting; nil when there are none.
	Setting func(key string) string
	HasUI   bool
	// NoInstalls says the user may not install programs on this machine, as
	// on a server that others use too.
	NoInstalls bool
	// TypeChosen says the caller picked WorkflowType for this session, so the
	// first message must not move it to another type.
	TypeChosen bool
	// ToModel is further middleware for what the models read; it sees text
	// after the secret filter.
	ToModel         []modelio.Middleware
	UITimeout       time.Duration
	BypassToolGuard bool
	AgentProfile    *agent.AgyProfile
	// Runtimes starts a runtime per model backend on first use. When it is set
	// the host may be created without a runtime at all, because every model
	// resolves to a runtime the manager starts lazily.
	Runtimes     RuntimeManager
	ProviderName string
	Logger       *slog.Logger
	Events       EventSink
	Policies     []agent.PermissionPolicy
	Runner       adapter.Runner
	Doer         llm.Doer
	Env          []string
	Models       spec.ModelConfig
	ModelConfig  func() (spec.ModelConfig, error)
	Secrets      llm.SecretSource
	Accounts     map[string]string
	Skills       SkillSettings
	// SkillSources installs skills from GitHub for /skills; nil has none.
	SkillSources *skillsource.Keeper
	Web          *toolloop.WebClient
	Runnable     failover.Runnable
	// Memory overrides the persistent memory store opened by the host. Tests and
	// the CLI use it to point at a store they already own.
	Memory *memory.Store
	// Registry is the single provider registry every model is resolved through.
	// It is handed to the engine (and through it to workers) so api, antigravity
	// and acp models behave identically above the transport.
	Registry *agent.BackendRegistry
	Resume   *HostResume
	// EffortNow, when set, is the default thinking level as the settings
	// hold it now; the run follows it until it sets its own Effort.
	EffortNow    func() string
	SteeringMode string
	FollowUpMode string
	// QueueModes, when set, are the steering and follow-up modes as the
	// settings hold them now; the run follows them where it set none itself.
	QueueModes   func() (steer, follow string)
	WorkflowType string
	// Metrics collects token, cost and runtime telemetry; nil lets the host
	// create one backed by its own run store.
	Metrics *metrics.Collector
	// Pricing prices model calls when the host creates its own collector.
	Pricing spec.ModelInfoer
}

type HostResume struct {
	SessionID   string
	Entries     []spec.Entry
	Interrupted bool
}

type Snapshot struct {
	SessionID    string
	Entries      []spec.Entry
	Stage        int
	Live         bool
	Model        string
	Effort       string
	WorkflowType string
}

type resumeState struct {
	reattached  bool
	interrupted bool
}

type HostState struct {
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
	WorkflowType string `json:"workflowType,omitempty"`
}

type queueItem struct {
	// do is work that has to wait until no turn runs.
	do func(context.Context) error
	// route is a typed prompt to check against the other workflow types
	// before it is delivered as deliverAs.
	route bool
	// start is the session's first message.
	start bool
	// switchTo names a workflow type the user already agreed to switch to,
	// ending any run; text, when set, is the request to carry over.
	switchTo   string
	deliverAs  string
	command    string
	args       string
	text       string
	steer      bool
	governance bool
	resume     bool
	user       bool
	followUp   bool
	// shown is what the user typed, when text is what it became, such as
	// the prompt of a skill they ran.
	shown string
	// images go with text.
	images []llm.Image
}

type uiAnswer struct {
	value string
	ok    bool
	// byModel says the model chose it while the user was away.
	byModel bool
}

type Host struct {
	// lastModels is the last model config read; see models.
	lastModels atomic.Pointer[spec.ModelConfig]

	harness      harness
	pages        toolbridge.Pages
	asked        questions
	runtimesMu   sync.Mutex
	runtimes     map[string]*hostRuntime
	runtimeOrder []string

	// driver is the workflow type the session runs; switchWorkflow can
	// replace the type underneath it.
	driver *routing.Driver
	// router picks the workflow type that fits a prompt; nil means the
	// classifier models. declinedTypes are the types the user turned down,
	// touched only on the queue loop.
	router        workflowRouter
	declinedTypes map[string]bool
	// toModel is what everything passes that a model of this session reads.
	toModel *modelio.Gate
	// vault holds the secrets the user typed; it is never written anywhere.
	vault *secrets.Keeper
	opts  Options
	log   *slog.Logger

	metrics       *metrics.Collector
	metricsStore  endminworkflow.Store
	metricsOpened bool
	// native times the agent's own tool calls; see observeNativeCall.
	native nativeCalls
	// infoNoted are the runs and sessions whose environment was recorded.
	infoNoted sync.Map
	infoOnce  sync.Once
	info      metrics.RunInfo

	// dirsMu guards the directories and workspace tools, which follow the
	// add_dirs and shell guard settings; see workspaceSets.
	dirsMu     sync.Mutex
	dirsKey    string
	workspaces []workspaceSet
	agentRoot  string

	driverCtx    context.Context
	driverCancel context.CancelFunc
	driverDone   chan struct{}

	accountsMu sync.RWMutex
	accounts   map[string]string

	queue *runQueue
	sess  *sessionState
	tools *toolState
	ui    *uiWaiters
	// vitals are the signs of life of models, tools and workers.
	vitals telemetry.Vitals
	meter  telemetry.Meter
	// following is set while a followSoon is queued.
	following atomic.Bool
	// turn is what the watch goroutine alone knows of the agent's turn in hand.
	inTurn turnUsage
	status statusSender
	perms  *permSeen

	ledger *failover.Ledger
	resume *resumeState

	// mem is the persistent user and repo memory opened under the agent
	// directory. It is closed with the host and never touches the repository.
	mem      *memory.Store
	memOwned bool
	memRepo  memory.RepoIdentity
	memMu    sync.Mutex
	track    memoryTrack
	// hind holds the learned tool-call rules of this repository.
	hind *hindsight.Engine
	// consolidating holds at most one background consolidation pass at a time.
	consolidating bool

	passthrough map[string]toolloop.Tool

	bridge *bridge
	jobs   jobTable
	// reviewing is set while /secrets is open.
	reviewing atomic.Bool
	// programs remembers what the user was asked to install.
	programs programRequests
	// attached is what the user attached to messages by reference.
	attached conversation.Files
	// instructing is set while /instructions is open.
	instructing atomic.Bool
	// installingSkills is set while /skills works.
	installingSkills atomic.Bool
	// recalling is set while /memory is open.
	recalling atomic.Bool
	listener  learning.Listener
	// files is what the session's model saw of the files.
	files atomic.Pointer[edit.Ledger]
	// guide is the user's guidance for every model of the session.
	guide *guidance.Guide
	// agyCache, cwdOnce and cwdResolved keep paths that tool calls check
	// against, resolved once.
	agyCache    atomic.Pointer[agyReadDirs]
	cwdOnce     sync.Once
	cwdResolved string
	// switching is set while a /switch-workflow question is on screen.
	switching atomic.Bool
	// routeFailed shows a failing classifier once, not on every prompt.
	routeFailed sync.Once
	// lastRequest is what the user last asked for, to carry into another
	// workflow type.
	lastRequest atomic.Pointer[request]
	// Only the queue loop sends skill hints, once per request and session.
	skillHintRequest, skillHintSession string
	changes                            changeLog
	away                               away
	// notes are for the model to read before its next prompt.
	notesMu sync.Mutex
	notes   string
	// awayNote says the user left or came back; awayTold is whether the
	// model was last told the user is away.
	awayNote string
	awayTold bool
	// said is the conversation so far, and carried what of it the current
	// session started with after a workflow switch.
	said        conversation.History
	carried     atomic.Pointer[string]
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
	_ spec.Host              = (*Host)(nil)
	_ agent.PermissionPolicy = (*StagePolicy)(nil)
)

func NewHost(ctx context.Context, rt *agent.Runtime, opts Options) (*Host, error) {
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
	wt, err := LookupType(opts.WorkflowType)
	if err != nil {
		return nil, err
	}
	opts.WorkflowType = wt.Name
	cwd, err := base.Cwd(opts.Cwd)
	if err != nil {
		return nil, err
	}
	opts.Cwd = cwd
	agentDir, err := filepath.Abs(opts.AgentDir)
	if err != nil {
		return nil, err
	}
	opts.AgentDir = agentDir
	hc, err := readHarness(os.Getenv("ENDMIN_HARNESS"))
	if err != nil {
		return nil, fmt.Errorf("harness configuration: %w", err)
	}
	ctx, err = sandbox.WithMode(ctx, cwd, hc.Sandbox)
	if err != nil {
		return nil, err
	}
	if opts.UITimeout <= 0 {
		opts.UITimeout = defaultUITimeout
	}
	steerMode, err := explicitDeliveryMode(opts.SteeringMode)
	if err != nil {
		return nil, err
	}
	followMode, err := explicitDeliveryMode(opts.FollowUpMode)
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
	} else if reflect.DeepEqual(opts.Models, spec.ModelConfig{}) {
		models, err := spec.LoadModelConfig(opts.AgentDir, nil)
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
		runtimes:      make(map[string]*hostRuntime, 2),
		opts:          opts,
		log:           opts.Logger,
		driver:        &routing.Driver{},
		declinedTypes: map[string]bool{},
		agentRoot:     base.ResolveLenient(agentDir),
		driverDone:    make(chan struct{}),
		queue:         &runQueue{wake: make(chan struct{}, 1), steered: make(chan struct{}, 1), idle: closedChannel(), steerMode: steerMode, followMode: followMode, liveModes: liveQueueModes(opts.QueueModes)},
		sess:          &sessionState{mode: ModeDefault, model: opts.Model, effort: opts.Effort, effortNow: opts.EffortNow, pin: opts.Pin},
		tools:         &toolState{},
		ui:            &uiWaiters{wait: map[string]chan uiAnswer{}},
		perms:         &permSeen{callIDs: map[string]struct{}{}},
		ledger:        failover.NewLedger(nil),
		now:           time.Now,
		accounts:      maps.Clone(opts.Accounts),
	}
	host.vault = newVault(host)
	host.toModel = modelio.NewGate(append([]modelio.Middleware{host.vault}, opts.ToModel...)...)
	host.openMetrics()
	if rt != nil {
		host.runtimes[primaryRuntimeKey] = &hostRuntime{profile: opts.AgentProfile, rt: rt}
		host.runtimeOrder = append(host.runtimeOrder, primaryRuntimeKey)
	}
	host.workspaceSets()
	if err := host.openMemory(ctx); err != nil {
		return nil, err
	}
	host.guide = newGuide(host)
	conversation.SweepPasted(host.log)
	if opts.AgentProfile != nil {
		if _, ok := host.cwdWorkspace(); !ok {
			return nil, ErrNoWorkspace
		}
	}
	client := opts.Web
	if client == nil {
		client = toolloop.NewWebClient()
	}
	host.passthrough = newPassthrough(host, client)
	started := false
	defer func() {
		if !started {
			if closeErr := host.harness.close(); closeErr != nil {
				host.log.Warn("close MCP servers", "error", closeErr)
			}
		}
	}()
	if err := host.openHarness(ctx, hc); err != nil {
		return nil, err
	}
	host.bridge, err = newBridge(ctx, host, BridgeServerURL, host.toolHandler())
	if err != nil {
		return nil, err
	}
	driver, err := host.newDriver(wt)
	if err != nil {
		return nil, errors.Join(err, host.bridge.close(ctx))
	}
	host.useType(wt, driver)
	host.emitWorkflow()
	if err := host.checkToolCollision(); err != nil {
		return nil, errors.Join(err, host.bridge.close(ctx), host.driver.Close())
	}
	if rt != nil {
		host.attach(rt, opts.AgentProfile)
	}
	ctx = base.WithProgramGetter(ctx, host.getProgram)
	host.driverCtx, host.driverCancel = context.WithCancel(ctx)
	host.driverCtx = llm.WithAccounts(host.driverCtx, host.accountFor)
	sessionSpec := spec.NewSessionSpec{}
	if opts.Resume != nil {
		sessionSpec.Entries = opts.Resume.Entries
		sessionSpec.ResumeID = opts.Resume.SessionID
	}
	reattached := false
	if _, err := host.NewSession(ctx, sessionSpec); err != nil {
		if sessionSpec.ResumeID == "" {
			return nil, errors.Join(err, host.bridge.close(ctx))
		}
		host.log.Warn("workflow: resume the agent session", "error", err)
		sessionSpec.ResumeID = ""
		stage, live := stageOf(sessionSpec.Entries)
		host.sess.store(slices.Clone(sessionSpec.Entries), stage, live)
		// A driver that starts its stage again opens the session it needs;
		// one opened here would be replaced at once.
		if !host.driver.RestartsOnResume() {
			if _, err := host.NewSession(ctx, sessionSpec); err != nil {
				return nil, errors.Join(err, host.bridge.close(ctx))
			}
		}
	} else if sessionSpec.ResumeID != "" {
		reattached = true
	}
	if opts.Resume != nil {
		host.resume = &resumeState{reattached: reattached, interrupted: opts.Resume.Interrupted}
	}
	if rt != nil {
		host.subscribe(host.primaryRuntime(), rt)
	}
	host.wg.Go(func() {
		defer base.Recover(func(err error) { host.emitError(host.SessionID(), err.Error()) })
		host.drive(host.driverCtx)
	})
	started = true
	return host, nil
}

func closedChannel() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func (h *Host) emit(kind agent.EventType, sessionID string, data any) {
	if h.opts.Events == nil {
		return
	}
	h.opts.Events(HostEvent{Type: kind, SessionID: sessionID, Time: h.now(), Data: data})
	// The queue decides whether the session is busy, and the model its
	// window and what the footer names.
	switch kind {
	case EventQueueUpdate, EventModelUpdate, EventEffortUpdate:
		h.statusChanged()
	}
}

func (h *Host) emitError(sessionID, message string) {
	h.emit(EventError, sessionID, ErrorData{Message: message})
}

func (h *Host) accountFor(provider string) string {
	h.accountsMu.RLock()
	defer h.accountsMu.RUnlock()
	return h.accounts[provider]
}

func (h *Host) accountChoices() map[string]string {
	h.accountsMu.RLock()
	defer h.accountsMu.RUnlock()
	if len(h.accounts) == 0 {
		return nil
	}
	return maps.Clone(h.accounts)
}

func (h *Host) setAccountChoice(provider, account string) {
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	if account == "" {
		delete(h.accounts, provider)
		return
	}
	if h.accounts == nil {
		h.accounts = map[string]string{}
	}
	h.accounts[provider] = account
}

func (h *Host) setAccounts(accounts map[string]string) {
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	h.accounts = maps.Clone(accounts)
}

func (h *Host) accountCtx(ctx context.Context) context.Context {
	return llm.WithAccounts(ctx, h.accountFor)
}

func (h *Host) liveAgySession() bool {
	hr := h.activeRuntime()
	return hr != nil && runtimeProvider(hr) == spec.DriverProvider
}

func (h *Host) Contains(path string) bool {
	if h.driver == nil {
		return false
	}
	return h.driver.ContainsVirtual(path)
}

func (h *Host) ReadFile(path string) ([]byte, error) {
	if h.driver == nil {
		return nil, ErrNoRuntime
	}
	return h.driver.ReadVirtual(path)
}

func (h *Host) describe() adapter.Description {
	return h.driver.Describe()
}

func (h *Host) Start(task string) error {
	return h.StartWith(task, Attached{})
}

// StartWith starts the session with a message and what is attached to it.
func (h *Host) StartWith(task string, with Attached) error {
	text := strings.TrimSpace(task)
	if text == "" && with.Empty() {
		return ErrEmptyTask
	}
	text, err := h.attached.Refer(text, with.Files)
	if err != nil {
		return err
	}
	h.enqueue(queueItem{start: true, text: text, images: with.Images})
	return nil
}

func (h *Host) Input(ctx context.Context, text, deliverAs string) error {
	return h.InputWith(ctx, text, Attached{}, deliverAs)
}

// InputWith is Input with what is attached to the message.
func (h *Host) InputWith(ctx context.Context, text string, with Attached, deliverAs string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if strings.TrimSpace(text) == "" && with.Empty() {
		return nil
	}
	if name, args, ok := parseCommand(text); ok && name == CmdAway {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestAway(args)
		return nil
	}
	if name, _, ok := parseCommand(text); ok && name == CmdGitInit {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestGitInit()
		return nil
	}
	if name, _, ok := parseCommand(text); ok && (name == CmdUndo || name == CmdRedo || name == CmdChanges) {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestChange(name)
		return nil
	}
	if name, ok := workflowAsked(text); ok {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestSwitch(name)
		return nil
	}
	// These two open questions of their own and work during a turn, so they do
	// not wait in the queue.
	if name, args, ok := parseCommand(text); ok && (name == CmdSwitchWorkflow || name == CmdSecrets || name == CmdInstructions || name == CmdMemory || name == CmdSkills) {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		switch name {
		case CmdSkills:
			h.requestSkills(args)
		case CmdSecrets:
			h.requestSecrets()
		case CmdInstructions:
			h.requestInstructions()
		case CmdMemory:
			h.requestMemory()
		default:
			h.requestSwitch(args)
		}
		return nil
	}
	images := with.Images
	text, err := h.attached.Refer(text, with.Files)
	if err != nil {
		return err
	}
	if h.shouldRoute(text) {
		h.enqueue(queueItem{route: true, text: text, images: images, deliverAs: deliverAs})
		return nil
	}
	h.deliverInputWith(ctx, text, images, deliverAs)
	return nil
}

// deliverInput hands a typed prompt to the workflow type and queues what it
// asks for.
func (h *Host) deliverInput(ctx context.Context, text, deliverAs string) {
	h.deliverInputWith(ctx, text, nil, deliverAs)
}

func (h *Host) deliverInputWith(ctx context.Context, text string, images []llm.Image, deliverAs string) {
	h.setRequest(text)
	if prompt, ok := h.skillPrompt(text); ok {
		h.queue.recordSent(prompt)
		if h.queue.push(queueItem{text: prompt, shown: text, images: images, user: true, followUp: deliverAs != DeliverAsSteer, steer: deliverAs == DeliverAsSteer}) {
			h.emitQueue()
		}
		return
	}
	res := h.driver.OnInput(ctx, adapter.InputEvent{Text: text, Source: "rpc", HasImages: len(images) > 0})
	switch res.Action {
	case adapter.InputHandled:
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: h.attached.AsTyped(text), Kind: kindForDeliverAs(deliverAs)})
		if res.SendAfter != nil {
			h.sendInput(res.SendAfter.Text, res.SendAfter.Opts, false)
		}
	case adapter.InputTransform:
		opts := spec.SendOpts{DeliverAs: deliverAs}
		if res.SendAfter != nil {
			opts = res.SendAfter.Opts
		}
		h.sendInputWith(res.Text, images, opts, true)
	default:
		h.sendInputWith(text, images, spec.SendOpts{DeliverAs: deliverAs}, true)
	}
}

func kindForDeliverAs(deliverAs string) string {
	if deliverAs == DeliverAsSteer {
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

func (h *Host) sendInput(text string, opts spec.SendOpts, user bool) {
	h.sendInputWith(text, nil, opts, user)
}

func (h *Host) sendInputWith(text string, images []llm.Image, opts spec.SendOpts, user bool) {
	h.queue.recordSent(text)
	item := queueItem{text: text, images: images, steer: opts.DeliverAs == DeliverAsSteer, user: user, followUp: user && opts.DeliverAs != DeliverAsSteer}
	if !user {
		h.enqueue(item)
		return
	}
	if h.queue.push(item) {
		h.emitQueue()
	}
}

func (h *Host) emitQueue() {
	h.emit(EventQueueUpdate, h.SessionID(), h.Queue())
}

func (h *Host) Queue() Queue {
	return h.attached.Queue(h.queue.snapshot())
}

func (h *Host) ClearQueue() Queue {
	removed := h.attached.Queue(h.queue.clearUser())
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
	return h.delivered(h.queue.takeSteer(sessionID))
}

// takeTyped takes everything the user typed for the turn in hand.
func (h *Host) takeTyped(sessionID string) []string {
	return h.delivered(h.queue.takeTyped(sessionID))
}

// delivered records texts taken from the queue as said to the agent.
func (h *Host) delivered(texts []string) []string {
	if len(texts) == 0 {
		return nil
	}
	for _, text := range texts {
		h.queue.recordSent(text)
	}
	for _, text := range texts {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: h.attached.AsTyped(text), Kind: "steer"})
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

func (h *Host) State() HostState {
	state := h.sess.state()
	state.Idle = h.queue.isIdle()
	state.Queue = h.queue.pending()
	steerMode, followMode := h.queue.modes()
	state.SteeringMode = string(steerMode)
	state.FollowUpMode = string(followMode)
	state.Pending = h.queue.snapshot()
	state.WorkflowType = h.driver.TypeName()
	return state
}

func (h *Host) WorkflowType() string {
	return h.driver.TypeName()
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
	h.stopStatus()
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
	if h.driver != nil {
		err = errors.Join(err, h.driver.Close())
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
	// The agent is gone, so nothing can read what was attached any more.
	err = errors.Join(err, h.closeRuntimes(ctx), h.attached.Close(), h.harness.close(), h.hook(ctx, "SessionEnd", "", nil, false))
	if h.mem != nil && h.memOwned {
		err = errors.Join(err, h.mem.Close())
	}
	if h.metricsOpened {
		err = errors.Join(err, h.metricsStore.Close())
	}
	return err
}

// openMetrics gives the host the collector its model, tool and cache records
// go to, creating one backed by the host's own run store when the caller
// supplies none. A caller-provided collector stays owned by the caller.
func (h *Host) openMetrics() {
	if h.opts.Metrics != nil {
		h.metrics = h.opts.Metrics
		return
	}
	h.metricsStore = endminworkflow.New(h.opts.AgentDir, nil)
	h.metricsOpened = true
	h.metrics = metrics.NewCollector(metrics.WithPricing(h.opts.Pricing), metrics.WithRunWriter(h.metricsStore))
}

// Metrics returns the collector that records token, cost and runtime telemetry.
func (h *Host) Metrics() *metrics.Collector {
	if h == nil {
		return nil
	}
	return h.metrics
}

// openMemory opens the persistent user and repo memory store under the agent
// directory. Memory never lives inside the project: the only file it owns is
// <agentDir>/memory.db, and an unreadable working tree degrades to a
// directory-based identity instead of failing the session.
func (h *Host) openMemory(ctx context.Context) error {
	defer h.openHindsight()
	if h.opts.Memory != nil {
		// A caller-provided store stays owned by the caller: the host must not
		// close a handle it did not open.
		h.mem = h.opts.Memory
		h.memRepo = h.mem.Repo()
		return nil
	}
	identity, err := memory.ResolveRepoID(ctx, h.opts.Cwd)
	if err != nil {
		h.log.Warn("workflow: resolve the repository identity; repo memory is unavailable", "error", err)
	} else {
		h.memRepo = identity
	}
	store, err := memory.Open(h.opts.AgentDir, h.memRepo)
	if err != nil {
		h.log.Warn("workflow: open persistent memory; memory tools are unavailable this session", "error", err)
		return nil
	}
	h.mem = store
	h.memOwned = true
	return nil
}

// memoryStore is the host's persistent memory, or nil when it could not open.
func (h *Host) memoryStore() *memory.Store {
	return h.mem
}

// agentSession is the live agent session, or nil when the host has none yet.
func (h *Host) agentSession() *agent.Session {
	session, err := h.sess.currentSession()
	if err != nil {
		return nil
	}
	return session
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
		h.vitals.Sign()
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
	if item.start {
		return h.startTask(ctx, item.text, item.images)
	}
	if item.do != nil {
		return item.do(ctx)
	}
	if item.switchTo != "" {
		return h.finishSwitch(ctx, item.switchTo, item.text)
	}
	if item.route {
		h.routeInput(ctx, item.text, item.images, item.deliverAs)
		return nil
	}
	if item.user {
		shown := h.attached.AsTyped(item.text)
		if item.shown != "" {
			shown = item.shown
		}
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: shown, Kind: itemKind(item)})
		h.emitUserImages(item.images)
		h.emitQueue()
	}
	if item.command == "" {
		if name, args, ok := parseCommand(item.text); ok {
			item.command = name
			item.args = args
		}
	}
	if item.command != "" {
		return h.runCommand(ctx, item.command, item.args)
	}
	return h.turnWith(ctx, item.text, item.images)
}

// runCommand runs one of the current workflow type's slash commands.
func (h *Host) runCommand(ctx context.Context, name, args string) error {
	if !h.typeHasCommand(name) {
		return fmt.Errorf(foreignCommandFmt, name, titleOf(h.driver.TypeName()), CmdSwitchWorkflow)
	}
	before := h.SessionID()
	if name == worker.LogsCommand {
		ctx = askUser(ctx)
	}
	err := h.driver.RunCommand(ctx, name, args)
	if after := h.SessionID(); after != before {
		h.driver.OnSessionStart(ctx)
	}
	return err
}

func (h *Host) turn(ctx context.Context, text string) error {
	return h.turnWith(ctx, text, nil)
}

func (h *Host) turnWith(ctx context.Context, text string, images []llm.Image) error {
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
	if next := h.followSettings(ctx, session); next != session {
		session = next
		h.queue.setActive(session)
	}
	stage, live := h.sess.stageInfo()
	list := h.primaryList()
	original := text
	h.said.Asked(original)
	defer h.said.Answered()
	text = h.takeNotes() + h.withSkillHint(session.ID(), text)
	if h.nativeTools() {
		defer h.watchChanges(ctx, "", nil)()
	} else {
		h.prepareChanges(ctx)
	}
	h.beginPrompt(session)
	if h.queue.takeAborted() {
		h.endPrompt()
		if ctx.Err() == nil {
			h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: true})
		}
		return nil
	}
	stop, promptErr := session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, text, images))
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
		h.ledger.Mark(current, kind, failover.ResetIn(failure))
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
		stop, promptErr = session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, prompt, images))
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
		h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: aborted})
	}
	if promptErr == nil && stop == acp.StopEndTurn && !aborted && !h.hasPendingPrompt() {
		reply := session.LastAssistantText()
		h.goOnAlone(reply)
		h.keepSecretsOutOfChat(reply)
	}
	h.learnFromTurn()
	h.maybeConsolidateMemory()
	return nil
}

// followSettings brings the open session in line with settings changed since
// it started, before its next turn: a changed primary pool moves it to the
// pool's first usable model, and the thinking level follows the default
// unless the run chose its own. It returns the session to prompt.
func (h *Host) followSettings(ctx context.Context, session *agent.Session) *agent.Session {
	list := h.primaryList()
	if h.sess.poolChanged(list) {
		if next, ok := h.firstUsable(list); ok && next != session.Model() {
			stage, live := h.sess.stageInfo()
			if h.serves(h.activeRuntime(), next) {
				h.Notify(LevelInfo, fmt.Sprintf("%s: switching %s → %s (the model settings changed)", stageTitle(stage, live), session.Model(), next))
				if err := h.setTurnModel(ctx, session, next); err != nil {
					h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				}
			} else if switched, err := h.switchSession(ctx, next, "the model settings changed"); err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
			} else {
				session = switched
			}
		}
	}
	if want := h.sess.desiredEffort(); want != "" && want != session.Effort() {
		setCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
		err := session.SetEffort(setCtx, want)
		cancel()
		if err != nil {
			h.log.Debug("workflow: follow the effort setting", "effort", want, "error", err)
		} else if session.Effort() == want {
			h.emit(EventEffortUpdate, session.ID(), map[string]any{"effort": want})
		}
	}
	return session
}

func (h *Host) firstUsable(list []string) (string, bool) {
	for _, model := range list {
		if model != "" && h.usable(model) {
			return model, true
		}
	}
	return "", false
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
	if promptErr == nil && reason != coding.StopReasonError {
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
	hr, _, err := h.runtimeForModel(ctx, next)
	if err != nil {
		return nil, err
	}
	h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s; moving to the %s driver)", stageTitle(stage, live), from, next, reason, hr.label()))
	h.sess.setForceFirst(next)
	previous := current.ID()
	if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, err
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

// switchPrompt rebuilds the prompt of a turn that was interrupted by a model or
// driver switch. A new session means the previous system prompt is gone, so the
// current persistent memory block is appended again: it is the one thing that
// must survive both a failover and compaction.
func (h *Host) switchPrompt(original string) string {
	kickoff := h.sess.kickoffText()
	parts := make([]string, 0, 4)
	if kickoff != "" {
		parts = append(parts, kickoff)
	}
	parts = append(parts, continuationPrompt)
	if original != "" && original != kickoff && original != continuationPrompt && !memory.HasBlock(original) {
		parts = append(parts, original)
	}
	h.resetMemory()
	return h.withMemory(prompt.Content(strings.Join(parts, "\n\n")), nil).String()
}

func (h *Host) replaceFailedSession(ctx context.Context) (*agent.Session, error) {
	previous := h.SessionID()
	h.emitError(previous, "previous session ended after cancel timeout; continuing in a new session")
	if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.entriesCopy()}); err != nil {
		return nil, fmt.Errorf("session ended after cancel timeout; start a new run: %w", err)
	}
	h.sessionReplaced(ctx, previous)
	return h.sess.currentSession()
}

func (h *Host) sessionReplaced(ctx context.Context, previous string) {
	if h.driver != nil {
		h.driver.OnSessionReplaced(ctx, previous)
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
		return coding.StopReasonError
	case violation:
		return coding.StopReasonError
	case message != "":
		return coding.StopReasonError
	}
	switch stop {
	case acp.StopCancelled:
		if terminate {
			return "stop"
		}
		return coding.StopReasonAborted
	case acp.StopMaxTokens, acp.StopMaxTurnRequests:
		return "length"
	case acp.StopRefusal:
		return coding.StopReasonError
	}
	return "stop"
}

func (h *Host) setEntries(entries []spec.Entry) (int, bool) {
	stage, live := stageOf(entries)
	h.sess.store(entries, stage, live)
	h.emit(EventStageUpdate, h.SessionID(), map[string]any{"stage": stage, "name": stageLabel(stage, live), "live": live})
	return stage, live
}

func (h *Host) paths() (string, []string) {
	return h.opts.Cwd, h.sessionDirs()
}

// workDirs are the run's directories besides its working directory: its own
// and those of the add_dirs setting as it is now.
func (h *Host) workDirs() []string {
	dirs := slices.Clone(h.opts.AddDirs)
	if h.opts.AddDirsNow != nil {
		dirs = append(dirs, h.opts.AddDirsNow()...)
	}
	return base.NormalizeDirs(dirs)
}

// sessionDirs are the directories an agent session may use besides the
// working directory: the work directories and the agent directory.
func (h *Host) sessionDirs() []string {
	return base.NormalizeDirs(append(h.workDirs(), h.opts.AgentDir))
}

// workspaceSets are the workspace tools for the directories and shell guard
// the settings hold now, built again only when either changed.
func (h *Host) workspaceSets() []workspaceSet {
	dirs := h.workDirs()
	guardMode := h.models().ShellGuardConfig().Mode
	key := guardMode + "\x00" + strings.Join(dirs, "\x00")
	h.dirsMu.Lock()
	defer h.dirsMu.Unlock()
	if h.workspaces != nil && key == h.dirsKey {
		return h.workspaces
	}
	h.workspaces = newWorkspaceSets(h.log, h.opts.Cwd, h.opts.AgentDir, dirs, guardMode, h.outsideReadable, guard.Ask(h))
	h.dirsKey = key
	return h.workspaces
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
	if err := base.Unmarshal(trimmed, &input); err != nil {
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

type ErrorData struct {
	Message string `json:"message"`
}

type UserMessageData struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

type AgentFallback struct {
	Agent   string `json:"agent,omitempty"`
	LogFile string `json:"logFile,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type AccountUpdate struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	From     string `json:"from,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

const (
	EventError       agent.EventType = "error"
	EventStageUpdate agent.EventType = "stage_update"
	// EventWorkflowUpdate says which workflow type the session runs, when it
	// opens and after every switch.
	EventWorkflowUpdate  agent.EventType = "workflow_update"
	EventSessionStart    agent.EventType = "session_start"
	EventModelUpdate     agent.EventType = "model_update"
	EventAccountUpdate   agent.EventType = "account_update"
	EventEffortUpdate    agent.EventType = "effort_update"
	EventToolsUpdate     agent.EventType = "tools_update"
	EventPolicyViolation agent.EventType = "policy_violation"
	EventAgentFallback   agent.EventType = "agent_fallback"
	EventAgentUnverified agent.EventType = "agent_unverified"
	EventBridgeReject    agent.EventType = "bridge_reject"
	EventUINotify        agent.EventType = "ui_notify"
	EventUIStatus        agent.EventType = "ui_status"
	EventUIWidget        agent.EventType = "ui_widget"
	EventWorkerActivity  agent.EventType = "worker_activity"
	// EventToolImages carries the images a tool showed the model.
	EventToolImages agent.EventType = "tool_images"
	// EventUserImages carries the images of the user's last message.
	EventUserImages agent.EventType = "user_images"
	EventUIRequest  agent.EventType = "ui_request"
	// EventUIResolved takes back a ui_request that was not answered.
	EventUIResolved     agent.EventType = "ui_resolved"
	EventQueueUpdate    agent.EventType = "queue_update"
	EventQueueRestored  agent.EventType = "queue_restored"
	EventUserMessage    agent.EventType = "user_message"
	EventOutputRejected agent.EventType = coding.EventOutputRejected
	EventOutputAccepted agent.EventType = coding.EventOutputAccepted
	EventVerdict        agent.EventType = coding.EventVerdict
)

func (h *Host) Resume() error {
	h.enqueue(queueItem{resume: true})
	return nil
}

func (h *Host) Snapshot() Snapshot {
	snapshot := h.sess.snapshot()
	snapshot.WorkflowType = h.driver.TypeName()
	return snapshot
}

func (h *Host) resumeRun(ctx context.Context) error {
	if h.resume == nil {
		return nil
	}
	before := h.SessionID()
	// Without a session the driver starts its stage again and says so.
	if !h.resume.reattached && before != "" {
		h.Notify(LevelWarning, "could not reattach the agent session; continuing in a new one")
	}
	cont := h.driver.OnResume(ctx, adapter.ResumeEvent{Reattached: h.resume.reattached, Interrupted: h.resume.interrupted})
	if h.SessionID() == "" {
		// The driver did not start its stage again after all.
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.snapshot().Entries}); err != nil {
			return err
		}
	}
	if cont {
		if _, ok := endminworkflow.StageMarker(h); ok {
			h.SendUserMessage(continuationPrompt, spec.SendOpts{})
		} else {
			h.Notify(LevelInfo, "previous turn was interrupted; send a message to continue")
		}
	}
	if after := h.SessionID(); after != before {
		h.driver.OnSessionStart(ctx)
	}
	return nil
}

type Entry struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type Resume struct {
	SessionID    string  `json:"sessionId"`
	Entries      []Entry `json:"entries"`
	Interrupted  bool    `json:"interrupted"`
	WorkflowType string  `json:"workflowType,omitempty"`
}

type Checkpoint struct {
	SessionID     string  `json:"sessionId"`
	WorkflowRunID string  `json:"workflowRunId,omitempty"`
	Stage         int     `json:"stage"`
	Live          bool    `json:"live"`
	Model         string  `json:"model,omitempty"`
	Effort        string  `json:"effort,omitempty"`
	Entries       []Entry `json:"entries,omitempty"`
	WorkflowType  string  `json:"workflowType,omitempty"`
}

func (r *Run) Checkpoint() Checkpoint {
	if r.host == nil {
		return Checkpoint{}
	}
	snapshot := r.host.Snapshot()
	return Checkpoint{
		SessionID:     snapshot.SessionID,
		WorkflowRunID: markerRunID(snapshot.Entries),
		Stage:         snapshot.Stage,
		Live:          snapshot.Live,
		Model:         snapshot.Model,
		Effort:        snapshot.Effort,
		Entries:       fromEntries(snapshot.Entries),
		WorkflowType:  snapshot.WorkflowType,
	}
}

func fromResume(resume *Resume) *HostResume {
	if resume == nil {
		return nil
	}
	return &HostResume{
		SessionID:   resume.SessionID,
		Entries:     toEntries(resume.Entries),
		Interrupted: resume.Interrupted,
	}
}

func toEntries(entries []Entry) []spec.Entry {
	if entries == nil {
		return nil
	}
	out := make([]spec.Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, spec.Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func fromEntries(entries []spec.Entry) []Entry {
	if entries == nil {
		return nil
	}
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, Entry{Type: entry.Type, Data: entry.Data})
	}
	return out
}

func markerRunID(entries []spec.Entry) string {
	type rawMarker struct {
		ID    *string `json:"id"`
		Stage *int    `json:"stage"`
	}
	for _, entry := range slices.Backward(entries) {
		if entry.Type != endminworkflow.MarkerType {
			continue
		}
		var marker rawMarker
		if err := json.Unmarshal(entry.Data, &marker); err != nil {
			continue
		}
		if marker.ID == nil || !endminworkflow.ValidRunID(*marker.ID) || marker.Stage == nil {
			continue
		}
		return *marker.ID
	}
	return ""
}

type DeliveryMode string

const (
	DeliveryOneAtATime DeliveryMode = "one-at-a-time"
	DeliveryAll        DeliveryMode = "all"
)

func ParseDeliveryMode(value string) (DeliveryMode, error) {
	switch DeliveryMode(value) {
	case "", DeliveryOneAtATime:
		return DeliveryOneAtATime, nil
	case DeliveryAll:
		return DeliveryAll, nil
	default:
		return "", ErrDeliveryMode
	}
}

// explicitDeliveryMode is a mode the run chose; empty stays empty, which
// follows the settings.
func explicitDeliveryMode(value string) (DeliveryMode, error) {
	if value == "" {
		return "", nil
	}
	return ParseDeliveryMode(value)
}

// liveQueueModes reads the queue modes from the settings when they are asked
// for; a value that does not parse counts as unset.
func liveQueueModes(read func() (string, string)) func() (DeliveryMode, DeliveryMode) {
	if read == nil {
		return nil
	}
	return func() (DeliveryMode, DeliveryMode) {
		steer, follow := read()
		steerMode, err := ParseDeliveryMode(steer)
		if err != nil {
			steerMode = ""
		}
		followMode, err := ParseDeliveryMode(follow)
		if err != nil {
			followMode = ""
		}
		return steerMode, followMode
	}
}

func normalizeDeliveryMode(mode DeliveryMode) DeliveryMode {
	if mode == "" {
		return DeliveryOneAtATime
	}
	return mode
}

type Attached = conversation.Attached
type Attachment = conversation.Attachment
type Queue = conversation.Queue

func queueFromItems(items []queueItem) Queue {
	queue := Queue{Steering: []string{}, FollowUp: []string{}}
	for _, item := range items {
		if !item.user {
			continue
		}
		if item.steer {
			queue.Steering = append(queue.Steering, item.text)
			continue
		}
		queue.FollowUp = append(queue.FollowUp, item.text)
	}
	return queue
}

type uiNotify struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type uiStatus struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

type uiWidget struct {
	Key   string   `json:"key"`
	Lines []string `json:"lines"`
}

type uiRequest struct {
	RequestID string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Options   []string `json:"options,omitempty"`
	Content   string   `json:"content,omitempty"`
	// Other lets the user type an answer instead of picking an option.
	Other bool `json:"other,omitempty"`
	// Cursor is the option a select starts on; empty is the first.
	Cursor string `json:"cursor,omitempty"`
	// Sensitive is set for a question that shows a secret: a frontend shows
	// it, and keeps nothing of it once it is answered.
	Sensitive bool `json:"sensitive,omitempty"`
}

func (h *Host) Notify(level, message string) {
	h.emit(EventUINotify, h.SessionID(), uiNotify{Level: level, Message: message})
}

func (h *Host) SetStatus(key, text string) {
	h.emit(EventUIStatus, h.SessionID(), uiStatus{Key: key, Text: text})
}

func (h *Host) SetWidget(key string, lines []string) {
	h.emit(EventUIWidget, h.SessionID(), uiWidget{Key: key, Lines: append([]string(nil), lines...)})
}

// WorkerActivity streams one live step of a worker run to the UI.
func (h *Host) WorkerActivity(activity worker.Activity) {
	h.vitals.Worker(activity)
	h.emit(EventWorkerActivity, h.SessionID(), activity)
}

func (h *Host) HasUI() bool {
	return h.opts.HasUI
}

func (h *Host) Select(ctx context.Context, title string, options []string) (string, bool) {
	return h.selectAt(ctx, title, options, "")
}

// selectAt is Select starting on the option cursor, so a list asked again
// after a pick stays where the user was.
func (h *Host) selectAt(ctx context.Context, title string, options []string, cursor string) (string, bool) {
	if !h.opts.HasUI {
		return "", false
	}
	answer, ok := h.requestUI(ctx, "select", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "select", Title: title, Options: append([]string(nil), options...), Cursor: cursor, Sensitive: ctx.Value(aboutSecret{}) != nil}
	})
	if !ok {
		return "", false
	}
	return answer.value, answer.ok
}

func (h *Host) Editor(ctx context.Context, title, content string) {
	if !h.opts.HasUI {
		return
	}
	h.requestUI(ctx, "editor", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "editor", Title: title, Content: content}
	})
}

func (h *Host) requestUI(ctx context.Context, kind string, build func(id string) uiRequest) (uiAnswer, bool) {
	timer := time.NewTimer(h.opts.UITimeout)
	defer timer.Stop()
	for {
		if h.answersItself(ctx) {
			answer, ok := h.answerForUser(ctx, build(""))
			if ok || h.Away() || ctx.Err() != nil {
				return answer, ok
			}
			// The user came back before the model chose: they answer.
			continue
		}
		var leaves <-chan struct{}
		if ctx.Value(forUser{}) == nil {
			leaves = h.begins()
		}
		waiter := make(chan uiAnswer, 1)
		id := h.ui.add(waiter)
		h.emit(EventUIRequest, h.SessionID(), build(id))
		select {
		case <-leaves:
			h.dropUI(id)
			answer, ok := h.answerForUser(ctx, build(id))
			if ok || h.Away() || ctx.Err() != nil {
				return answer, ok
			}
		case answer := <-waiter:
			h.vitals.Sign()
			h.forgetUI(id)
			return answer, true
		case <-timer.C:
			h.dropUI(id)
			return uiAnswer{}, false
		case <-ctx.Done():
			h.dropUI(id)
			return uiAnswer{}, false
		}
	}
}

// uiResolved says a question needs no answer any more.
type uiResolved struct {
	RequestID string `json:"requestId"`
}

// dropUI takes a question off the screen that nobody answered.
func (h *Host) dropUI(id string) {
	h.forgetUI(id)
	h.emit(EventUIResolved, h.SessionID(), uiResolved{RequestID: id})
}

func (h *Host) forgetUI(id string) {
	h.ui.forget(id)
}
