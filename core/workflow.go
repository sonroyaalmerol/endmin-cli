package core

import (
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

	"github.com/sonroyaalmerol/endmin-cli/core/internal/away"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/guide"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/harness"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/learning"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/leases"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/pool"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/quota"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/requests"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/standing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
	"go.opentelemetry.io/otel/trace"
)

const (
	// defaultUITimeout is long because a question waits for a person who may
	// be away; giving up early would read as a refusal they never made.
	defaultUITimeout = time.Hour
	defaultTimeout   = 30 * time.Second

	BridgeServerURL  = policy.BridgeServerURL
	BridgeSocketArg  = toolbridge.SocketArg
	BridgeSubcommand = "mcp-bridge"

	ProviderName = "Antigravity"
)

const (
	CmdAway      = away.Cmd
	CmdMemory    = learning.CmdMemory
	LearnSetting = learning.LearnSetting
	uiSelect     = "select"
	uiSecret     = "secret"
)

type (
	StagePolicy     = policy.StagePolicy
	PolicyViolation = policy.PolicyViolation
)

var (
	ErrNoAgentDir    = errors.New("workflow: agent directory is required")
	ErrNoRuntime     = errors.New("workflow: agent runtime is required")
	ErrEmptyTask     = errors.New("the task must not be empty")
	ErrUnsupported   = errors.New("workflow: model completion and API keys are not available; agy runs the model")
	ErrUIRequest     = errors.New("workflow: ui request not found")
	ErrBridgeToken   = toolbridge.ErrBridgeToken
	ErrUnknownTool   = toolbridge.ErrUnknownTool
	ErrInactiveTool  = errors.New("workflow: tool is not active in the current stage")
	ErrPolicyReject  = policy.ErrPolicyReject
	ErrSessionAbsent = errors.New("workflow: no agent session is open")
	ErrAgentDirPath  = errors.New("workflow: the path is inside the harness agent directory")
	ErrNoWorkspace   = errors.New("workflow: the cwd workspace tools are unavailable; the custom agent cannot advertise them")
	ErrDeliveryMode  = conversation.ErrDeliveryMode
)

var commandNames = map[string]bool{
	coding.CmdWorkflow:      true,
	coding.CmdWorkflowBegin: true,
	coding.CmdWorkflowNext:  true,
	CmdStop:                 true,
	CmdLeases:               true,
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
	// Entry is the stage the chosen type begins the first message at.
	Entry string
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
	Memory   *memory.Store
	Embedder cold.Embedder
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
	Metrics        *metrics.Collector
	TracerProvider trace.TracerProvider
	// Pricing prices model calls when the host creates its own collector.
	Pricing spec.ModelInfoer
	// Replay is everything the run published, for a session that carries a
	// lost one on.
	Replay func() []runs.Event
}

type HostResume struct {
	transcript  []transcript.Item
	SessionID   string
	Entries     []spec.Entry
	Interrupted bool
	Jobs        []string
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
	// items are the transcript the run was restored with.
	items       []transcript.Item
	recovered   bool
	reattached  bool
	interrupted bool
	// jobs ran in the background when the daemon stopped, and will not end.
	jobs []string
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

type request struct{ id, text string }

func (h *Host) setRequest(text string) {
	h.lastRequest.Store(&request{id: h.NewID(), text: text})
	h.listener.Hear(text)
}

type Host struct {
	// lastModels is the last model config read; see models.
	lastModels atomic.Pointer[spec.ModelConfig]

	harness      harness.Harness
	pages        toolbridge.Pages
	observations results.History
	asked        questions
	// runtimes are the agent processes of the run. The one the host was
	// created with answers listings before any other starts.
	runtimes pool.Pool[*hostRuntime]

	// driver is the workflow in front: home, or the workflow home handed
	// work to.
	driver *routing.Driver
	// toModel is what everything passes that a model of this session reads.
	toModel *modelio.Gate
	// vault holds the secrets the user typed; it is never written anywhere.
	vault *secrets.Keeper
	opts  Options
	log   *slog.Logger

	metrics        *metrics.Collector
	metricsStore   endminworkflow.Store
	metricsOpened  bool
	tracerProvider trace.TracerProvider
	insights       *telemetry.Insights

	// dirsMu guards the directories and workspace tools, which follow the
	// add_dirs and shell guard settings; see workspaceSets.
	dirsMu     sync.Mutex
	dirsKey    string
	workspaces []workspaceSet
	background *toolloop.Background
	agentRoot  string
	outside    guard.Outside

	driverCtx    context.Context
	driverCancel context.CancelFunc
	driverDone   chan struct{}

	accounts quota.Choices

	queue *conversation.RunQueue
	sess  *sessionState
	tools *toolState
	ui    *uiWaiters
	// vitals are the signs of life of models, tools and workers.
	vitals telemetry.Vitals
	meter  telemetry.Meter
	// following is set while a followSoon is queued.
	following atomic.Bool
	inTurnMu  sync.Mutex
	inTurn    telemetry.Turn
	status    statusSender
	perms     *permSeen

	ledger *failover.Ledger
	// bridgeReached is the last session whose agent called one of endmin's
	// tools; see missedBridge.
	bridgeReached atomic.Value
	resume        *resumeState

	// mem is the persistent user and repo memory opened under the agent
	// directory. It is closed with the host and never touches the repository.
	mem      *memory.Store
	memOwned bool
	memRepo  memory.RepoIdentity
	learner  *learning.Memory
	standing standing.Reminder
	// hind holds the learned tool-call rules of this repository.
	hind *hindsight.Engine

	passthrough map[string]toolloop.Tool

	bridge   *toolbridge.Bridge
	jobs     toolbridge.JobTable
	jobShown atomic.Pointer[func(job, sessionID string, failed bool, text string)]
	// reviewing is set while /secrets is open.
	reviewing atomic.Bool
	// programs remembers what the user was asked to install.
	programs *requests.Programs
	// attached is what the user attached to messages by reference.
	attached conversation.Files
	listener learning.Listener
	// files is what the session's model saw of the files.
	files atomic.Pointer[edit.Ledger]
	// guide is the user's guidance for every model of the session.
	guide *guide.Session
	// agyCache, cwdOnce and cwdResolved keep paths that tool calls check
	// against, resolved once.
	agyCache    atomic.Pointer[agyReadDirs]
	cwdOnce     sync.Once
	cwdResolved string
	// lastRequest is what the user last asked for, to carry into another
	// workflow type.
	lastRequest atomic.Pointer[request]
	changes     *undo.ChangeLog
	away        away.Deputy

	handover handover
	// stack is home and the workflows called on top of it, and the
	// transcript of the conversation.
	stack       stackState
	leases      leases.Keeper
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
	wt, err := LookupTypeIn(opts.Cwd, opts.WorkflowType)
	if err != nil {
		return nil, err
	}
	opts.WorkflowType = wt.Name
	cwd, err := fspath.Cwd(opts.Cwd)
	if err != nil {
		return nil, err
	}
	opts.Cwd = cwd
	agentDir, err := filepath.Abs(opts.AgentDir)
	if err != nil {
		return nil, err
	}
	opts.AgentDir = agentDir
	hc, err := harness.Read(os.Getenv("ENDMIN_HARNESS"))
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
		opts:           opts,
		log:            opts.Logger,
		driver:         &routing.Driver{},
		background:     toolloop.NewBackground(),
		agentRoot:      fspath.ResolveLenient(agentDir),
		driverDone:     make(chan struct{}),
		queue:          conversation.NewRunQueue(isCommandText, steerMode, followMode, conversation.LiveModes(opts.QueueModes)),
		sess:           &sessionState{mode: ModeDefault, model: opts.Model, effort: opts.Effort, effortNow: opts.EffortNow, pin: opts.Pin},
		tools:          &toolState{},
		ui:             &uiWaiters{wait: map[string]chan uiAnswer{}},
		perms:          &permSeen{callIDs: map[string]struct{}{}},
		ledger:         failover.NewLedger(nil),
		now:            time.Now,
		tracerProvider: opts.TracerProvider,
	}
	host.accounts.Replace(opts.Accounts)
	host.away.Bind(awayAdapter{h: host}, CmdSecrets)
	host.changes = undo.NewChangeLog(undoAdapter{h: host})
	host.outside = guard.AskOutside(host, host.agentRoot)
	host.learner = learning.NewMemory(learningAdapter{h: host})
	host.insights = telemetry.NewInsights(insightsHost{h: host})
	host.vault = newVault(host)
	host.toModel = modelio.NewGate(append([]modelio.Middleware{host.vault}, opts.ToModel...)...)
	host.programs = &requests.Programs{Host: host, NoInstalls: opts.NoInstalls, Env: opts.Env, Vault: host.vault, ToModel: host.toModel, Log: host.log, Technician: host.technician}
	host.leases.Bind(leaseHost{host}, host.log, func() *remote.Executor { return ops.NewExecutor(host.deps()) })
	started := false
	defer func() {
		if !started {
			if closeErr := host.closeStores(); closeErr != nil {
				host.log.Warn("close the stores", "error", closeErr)
			}
		}
	}()
	host.openMetrics()
	if rt != nil {
		host.runtimes.Add(primaryRuntimeKey, &hostRuntime{profile: opts.AgentProfile, rt: rt})
	}
	host.workspaceSets()
	if err := host.openMemory(ctx); err != nil {
		return nil, err
	}
	host.guide = guide.New(guideAdapter{h: host}, host.mem, host.opts.AgentDir, host.opts.Cwd, host.opts.Skills)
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
	defer func() {
		if !started {
			if closeErr := host.harness.Close(); closeErr != nil {
				host.log.Warn("close MCP servers", "error", closeErr)
			}
		}
	}()
	if err := host.harness.Open(ctx, host.opts.Cwd, host.opts.Env, hc); err != nil {
		return nil, err
	}
	host.bridge, err = newSessionBridge(ctx, host, BridgeServerURL, host.toolHandler())
	if err != nil {
		return nil, err
	}
	host.stack.log.Record = host.recordTranscript
	var restored []transcript.Item
	if opts.Resume != nil {
		restored = opts.Resume.transcript
		host.stack.log.Seed(restored)
	}
	// The workflows still open are in the stack again, the last called in
	// front. A workflow the caller chose is in front from the start, and so
	// is the run of an older conversation whose start the transcript lacks.
	host.stack.frames = restoreStack(restored)
	host.leases.Restore(restored)
	if wt.Name != TypeHome && len(host.stack.frames) == 1 {
		_, live := stageOf(entriesOf(opts.Resume))
		if opts.TypeChosen && opts.Resume == nil || opts.Resume != nil && live {
			host.stack.frames = append(host.stack.frames, frame{workflow: wt.Name, runID: markerRunID(entriesOf(opts.Resume))})
		}
	}
	front, err := host.typeOf(host.stack.top().workflow)
	if err != nil {
		return nil, errors.Join(err, host.bridge.Close(ctx))
	}
	driver, err := host.newDriver(front, host.stack.top().call)
	if err != nil {
		return nil, errors.Join(err, host.bridge.Close(ctx))
	}
	host.useType(front, driver)
	host.emitWorkflow()
	if err := host.checkToolCollision(); err != nil {
		return nil, errors.Join(err, host.bridge.Close(ctx), host.driver.Close())
	}
	if rt != nil {
		host.attach(rt, opts.AgentProfile)
	}
	ctx = base.WithProgramGetter(ctx, host.programs.Get)
	host.driverCtx, host.driverCancel = context.WithCancel(ctx)
	host.driverCtx = llm.WithAccounts(host.driverCtx, host.accounts.For)
	sessionSpec := spec.NewSessionSpec{}
	if opts.Resume != nil {
		sessionSpec.Entries = opts.Resume.Entries
		sessionSpec.ResumeID = opts.Resume.SessionID
	}
	reattached := false
	if _, err := host.NewSession(ctx, sessionSpec); err != nil {
		if sessionSpec.ResumeID == "" {
			return nil, errors.Join(err, host.bridge.Close(ctx))
		}
		if !errors.Is(err, agent.ErrResumeUnsupported) {
			host.log.Warn("workflow: resume the agent session", "error", err)
		}
		host.lost(sessionSpec.ResumeID)
		sessionSpec.ResumeID = ""
		stage, live := stageOf(sessionSpec.Entries)
		host.sess.store(slices.Clone(sessionSpec.Entries), stage, live)
		// A driver that starts its stage again opens the session it needs;
		// one opened here would be replaced at once.
		if !host.driver.RestartsOnResume() {
			if _, err := host.NewSession(ctx, sessionSpec); err != nil {
				return nil, errors.Join(err, host.bridge.Close(ctx))
			}
		}
	} else if sessionSpec.ResumeID != "" {
		reattached = true
	}
	if opts.Resume != nil {
		host.resume = &resumeState{reattached: reattached, interrupted: opts.Resume.Interrupted, items: restored, jobs: opts.Resume.Jobs}
		// Home's new session starts from the transcript.
		host.resume.recovered = !reattached && host.homeInFront() && len(opts.Resume.transcript) > 0
	}
	if rt != nil {
		host.subscribe(host.runtimes.Get(primaryRuntimeKey), rt)
	}
	host.leases.Arm()
	host.wg.Go(func() {
		defer base.Recover(func(err error) { host.emitError(host.SessionID(), err.Error()) })
		host.drive(host.driverCtx)
	})
	started = true
	return host, nil
}

func (h *Host) emit(kind agent.EventType, sessionID string, data any) {
	if h.opts.Events == nil {
		return
	}
	h.opts.Events(HostEvent{Type: kind, SessionID: sessionID, Time: h.now(), Data: data})
	// The queue decides whether the session is busy, and the model its
	// window and what the footer names, as does the stack.
	switch kind {
	case EventQueueUpdate, EventModelUpdate, EventEffortUpdate, EventWorkflowUpdate:
		h.statusChanged()
	}
}

func (h *Host) emitError(sessionID, message string) {
	h.emit(EventError, sessionID, ErrorData{Message: message})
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
	h.enqueue(conversation.Item{Start: true, Text: text, Images: with.Images})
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
		h.changes.RequestChange(name)
		return nil
	}
	if name, args, ok := parseCommand(text); ok && name == CmdLeases {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.leases.Request(ctx, args)
		return nil
	}
	if name, args, ok := parseCommand(text); ok && name == CmdStop {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestStop(ctx, args)
		return nil
	}
	if wt, task, ok := h.workflowCommand(text); ok {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		h.requestWorkflow(wt, task)
		return nil
	}
	// These two open questions of their own and work during a turn, so they do
	// not wait in the queue.
	if name, args, ok := parseCommand(text); ok && (name == CmdSecrets || name == CmdInstructions || name == CmdMemory || name == CmdSkills) {
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: text, Kind: kindForDeliverAs(deliverAs)})
		switch name {
		case CmdSkills:
			h.guide.RequestSkills(args)
		case CmdSecrets:
			h.requestSecrets()
		case CmdInstructions:
			h.guide.RequestInstructions()
		default:
			h.requestMemory()
		}
		return nil
	}
	images := with.Images
	text, err := h.attached.Refer(text, with.Files)
	if err != nil {
		return err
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
	h.recordInput(text)
	if prompt, ok := h.guide.SkillPrompt(text); ok {
		h.queue.RecordSent(prompt)
		if h.queue.Push(conversation.Item{Text: prompt, Shown: text, Images: images, User: true, FollowUp: deliverAs != DeliverAsSteer, Steer: deliverAs == DeliverAsSteer}) {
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

func itemKind(item conversation.Item) string {
	if item.Steer {
		return "steer"
	}
	if item.FollowUp {
		return "followUp"
	}
	return "prompt"
}

func (h *Host) sendInput(text string, opts spec.SendOpts, user bool) {
	h.sendInputWith(text, nil, opts, user)
}

func (h *Host) sendInputWith(text string, images []llm.Image, opts spec.SendOpts, user bool) {
	h.queue.RecordSent(text)
	item := conversation.Item{Text: text, Images: images, Steer: opts.DeliverAs == DeliverAsSteer, User: user, FollowUp: user && opts.DeliverAs != DeliverAsSteer}
	if !user {
		h.enqueue(item)
		return
	}
	if h.queue.Push(item) {
		h.emitQueue()
	}
}

func (h *Host) emitQueue() {
	h.emit(EventQueueUpdate, h.SessionID(), h.Queue())
}

func (h *Host) Queue() Queue {
	return h.attached.Queue(h.queue.Snapshot())
}

func (h *Host) ClearQueue() Queue {
	removed := h.attached.Queue(h.queue.ClearUser())
	h.emitQueue()
	return removed
}

func (h *Host) SetSteeringMode(mode string) error {
	parsed, err := ParseDeliveryMode(mode)
	if err != nil {
		return err
	}
	h.queue.SetSteeringMode(parsed)
	return nil
}

func (h *Host) SetFollowUpMode(mode string) error {
	parsed, err := ParseDeliveryMode(mode)
	if err != nil {
		return err
	}
	h.queue.SetFollowUpMode(parsed)
	return nil
}

func (h *Host) takeSteering(sessionID string) []string {
	texts := h.delivered(h.queue.TakeSteer(sessionID))
	if told := h.away.TakeTold(); told != "" {
		texts = append(texts, told)
	}
	return texts
}

// takeTyped takes everything the user typed for the turn in hand.
func (h *Host) takeTyped(sessionID string) []string {
	return h.delivered(h.queue.TakeTyped(sessionID))
}

// delivered records texts taken from the queue as said to the agent.
func (h *Host) delivered(texts []string) []string {
	if len(texts) == 0 {
		return nil
	}
	for _, text := range texts {
		h.queue.RecordSent(text)
		h.recordEvent(metrics.EventSteering, "user", "")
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
	session, prompting, removed := h.queue.Abort()
	if len(removed) > 0 {
		h.emit(EventQueueRestored, h.SessionID(), conversation.QueueOf(removed))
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
	state.Idle = h.queue.IsIdle()
	state.Queue = h.queue.Pending()
	steerMode, followMode := h.queue.Modes()
	state.SteeringMode = string(steerMode)
	state.FollowUpMode = string(followMode)
	state.Pending = h.queue.Snapshot()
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
	if !h.queue.Close() {
		return nil
	}
	h.leases.Close()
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
		err = errors.Join(err, h.bridge.Close(ctx))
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
	err = errors.Join(err, h.closeRuntimes(ctx), h.background.Close(), h.attached.Close(), h.harness.Close(), h.hook(ctx, "SessionEnd", "", nil, false))
	return errors.Join(err, h.closeStores())
}

// agentSession is the live agent session, or nil when the host has none yet.
func (h *Host) agentSession() *agent.Session {
	session, err := h.sess.currentSession()
	if err != nil {
		return nil
	}
	return session
}

func (h *Host) enqueue(item conversation.Item) {
	h.queue.Push(item)
}

var lostJobs = prompt.New("core/lostJobs", "The daemon restarted while these tools ran in the background, so their results will never come: {{.Jobs}}. Check what they finished in the workspace, then start again what is still needed.", "Jobs")

func Commands() []string {
	return slices.Sorted(maps.Keys(commandNames))
}

type ErrorData struct {
	Message string `json:"message"`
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
	EventUserMessage    agent.EventType = runs.EventUserMessage
	EventOutputRejected agent.EventType = coding.EventOutputRejected
	EventOutputAccepted agent.EventType = coding.EventOutputAccepted
)

func (h *Host) Resume() error {
	h.enqueue(conversation.Item{Resume: true})
	return nil
}

func (h *Host) Snapshot() Snapshot {
	snapshot := h.sess.snapshot()
	snapshot.WorkflowType = h.driver.TypeName()
	return snapshot
}

type DeliveryMode = conversation.DeliveryMode

const (
	DeliveryOneAtATime = conversation.DeliveryOneAtATime
	DeliveryAll        = conversation.DeliveryAll
)

func ParseDeliveryMode(value string) (DeliveryMode, error) {
	return conversation.ParseDeliveryMode(value)
}

// explicitDeliveryMode is a mode the run chose; empty stays empty, which
// follows the settings.
func explicitDeliveryMode(value string) (DeliveryMode, error) {
	if value == "" {
		return "", nil
	}
	return ParseDeliveryMode(value)
}

type Attached = conversation.Attached
type Attachment = conversation.Attachment
type Queue = conversation.Queue

const governancePrefix = "The %s call was blocked by the %s workflow: %s. Continue the current stage within its rules."

type Previews interface {
	For(runID string, dirs []string) preview.ForRun
}

func WithPreviews(p Previews) Option {
	return func(o *options) { o.previews = p }
}

func (r *Run) Notify(level, message string) {
	if r.host != nil {
		r.host.Notify(level, message)
	}
}

func WithGitHub(g adapter.GitHub) Option {
	return func(o *options) { o.gitHub = g }
}

func (h *Host) hook(ctx context.Context, event, name string, args json.RawMessage, failed bool) error {
	return h.harness.Hook(ctx, h.opts.Cwd, h.opts.Env, event, name, args, failed)
}

func (h *Host) nativeTools() bool {
	return strings.HasPrefix(h.activeRuntime().runtimeKey(), "acp")
}

type SkillSettings = guide.SkillSettings

type SkillCommand = guide.SkillCommand

const (
	CmdInstructions = guide.CmdInstructions
	CmdSkills       = guide.CmdSkills
	CmdUndo         = undo.CmdUndo
	CmdRedo         = undo.CmdRedo
	CmdChanges      = undo.CmdChanges
)

func WithSkillSources(k *skillsource.Keeper) Option {
	return func(o *options) { o.skillSources = k }
}

func SkillCommands(agentDir, cwd string, settings SkillSettings) []SkillCommand {
	return guide.SkillCommands(agentDir, cwd, settings, commandNames)
}
