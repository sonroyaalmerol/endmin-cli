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
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/away"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/guide"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/harness"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/learning"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/standing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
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

type uiAnswer struct {
	value string
	ok    bool
	// byModel says the model chose it while the user was away.
	byModel bool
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
	runtimesMu   sync.Mutex
	runtimes     map[string]*hostRuntime
	runtimeOrder []string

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

	accountsMu sync.RWMutex
	accounts   map[string]string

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
	inTurn    turnUsage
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
	programs programRequests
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
	away        away.State
	// notes are for the model to read before its next prompt.
	notesMu sync.Mutex
	notes   string
	// told is what the model is told during a turn: it comes with the next
	// tool result, or else with the next prompt, and never starts a turn.
	told string

	handover handover
	// awayNote says the user left or came back; awayTold is whether the
	// model was last told the user is away.
	awayNote string
	awayTold bool
	// stack is home and the workflows called on top of it, and the
	// transcript of the conversation.
	stack       stackState
	leases      leaseKeeper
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
		runtimes:       make(map[string]*hostRuntime, 2),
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
		accounts:       maps.Clone(opts.Accounts),
		tracerProvider: opts.TracerProvider,
	}
	host.changes = undo.NewChangeLog(undoAdapter{h: host})
	host.outside = guard.AskOutside(host, host.agentRoot)
	host.learner = learning.NewMemory(learningAdapter{h: host})
	host.insights = telemetry.NewInsights(insightsHost{h: host})
	host.vault = newVault(host)
	host.toModel = modelio.NewGate(append([]modelio.Middleware{host.vault}, opts.ToModel...)...)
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
		host.runtimes[primaryRuntimeKey] = &hostRuntime{profile: opts.AgentProfile, rt: rt}
		host.runtimeOrder = append(host.runtimeOrder, primaryRuntimeKey)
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
	host.restoreLeases(restored)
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
		host.subscribe(host.primaryRuntime(), rt)
	}
	host.armLeaseTimers()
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
		h.requestLeases(ctx, args)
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
	h.notesMu.Lock()
	told := strings.TrimSpace(h.told)
	h.told = ""
	h.notesMu.Unlock()
	if told != "" {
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
	h.closeLeases()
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

// closeStores closes the stores the host opened itself.
func (h *Host) closeStores() error {
	var err error
	if h.mem != nil && h.memOwned {
		err = h.mem.Close()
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

func (h *Host) recorder() metrics.Recorder {
	return otelmetrics.WrapRecorder(h.metrics, h.tracerProvider)
}

func (h *Host) openMemory(ctx context.Context) error {
	defer h.openHindsight(ctx)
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
	store, err := memory.Open(ctx, h.opts.AgentDir, h.memRepo)
	if err != nil {
		h.log.Warn("workflow: open persistent memory; memory tools are unavailable this session", "error", err)
		return nil
	}
	store.SetEmbedder(h.opts.Embedder)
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

func (h *Host) enqueue(item conversation.Item) {
	h.queue.Push(item)
}

func (h *Host) drive(ctx context.Context) {
	defer close(h.driverDone)
	for {
		item, ok := h.queue.Next()
		if !ok {
			select {
			case <-h.queue.Wake():
				continue
			case <-ctx.Done():
				return
			}
		}
		h.vitals.Sign()
		err := h.run(ctx, item)
		h.queue.Release()
		if err != nil {
			h.log.Debug("workflow: driver", "error", err)
			h.emitError(h.SessionID(), err.Error())
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (h *Host) run(ctx context.Context, item conversation.Item) error {
	if item.Resume {
		return h.resumeRun(ctx)
	}
	if item.Start {
		return h.startTask(ctx, item.Text, item.Images)
	}
	if item.Do != nil {
		return item.Do(ctx)
	}
	if item.User {
		shown := h.attached.AsTyped(item.Text)
		if item.Shown != "" {
			shown = item.Shown
		}
		h.emit(EventUserMessage, h.SessionID(), UserMessageData{Text: shown, Kind: itemKind(item)})
		h.emitUserImages(item.Images)
		h.emitQueue()
	}
	if item.Command == "" {
		if name, args, ok := parseCommand(item.Text); ok {
			item.Command = name
			item.Args = args
		}
	}
	if item.Command != "" {
		return h.runCommand(ctx, item.Command, item.Args)
	}
	return h.turnWith(ctx, item.Text, item.Images)
}

// runCommand runs one of the current workflow type's slash commands.
func (h *Host) runCommand(ctx context.Context, name, args string) error {
	if !h.typeHasCommand(name) {
		return fmt.Errorf(foreignCommandFmt, name, h.titleOf(h.driver.TypeName()), CmdStop)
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
		h.queue.SetActive(session)
	}
	if next := h.followSettings(ctx, session); next != session {
		session = next
		h.queue.SetActive(session)
	}
	stage, live := h.sess.stageInfo()
	list := h.leadList()
	original := text
	text = h.takeNotes() + h.guide.WithSkillHint(session.ID(), text)
	if h.nativeTools() {
		defer h.changes.Watch(ctx, "", nil)()
	} else {
		h.changes.Prepare(ctx)
	}
	h.beginPrompt(session)
	if h.queue.TakeAborted() {
		h.endPrompt()
		if ctx.Err() == nil {
			h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: true})
		}
		return nil
	}
	stop, promptErr := session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, text, images))
	terminate := h.queue.TakeTerminate()
	violation := h.queue.TakeViolation()
	aborted := h.queue.TakeAborted()
	message := session.ErrorMessage()
	reason := mapStop(stop, promptErr, message, terminate, violation)
	for range list {
		failure := promptErrorText(promptErr, message)
		current := session.Model()
		kind, why := failover.Unavailable, bridgeUnreached
		unreached := !turnFailoverReady(ctx, session, promptErr, reason, failure)
		if !unreached {
			kind = failover.ClassifyText(failure)
			why = failover.Label(kind)
		} else if ctx.Err() != nil || aborted || promptErr != nil || stop != acp.StopEndTurn || !live || !h.missedBridge(session) {
			break
		}
		if !unreached {
			h.ledger.Mark(current, kind, failover.Cooldown(errors.New(failure), kind))
		}
		active := h.activeRuntime()
		var next string
		var ok bool
		if unreached || advertisesFallbacks(session) {
			next, ok = h.nextModelWhere(list, current, func(model string) bool { return !h.serves(active, model) })
		} else {
			next, ok = h.nextModel(list, current)
		}
		if !ok {
			if unreached {
				h.Notify(LevelWarning, fmt.Sprintf(bridgeUnreachedFmt, stageTitle(stage, live), current))
			}
			break
		}
		if unreached {
			// Only now: a model with nothing to replace it must stay usable.
			h.ledger.Mark(current, kind, 0)
		}
		prompt := original
		if h.queue.ToolCount() > 0 {
			prompt = continuationPrompt
		}
		if !h.serves(active, next) {
			session, err = h.switchSession(ctx, next, why)
			if err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
			h.queue.SetActive(session)
			prompt = h.switchPrompt(original)
			if mid := h.queue.MidTurnTexts(); len(mid) > 0 {
				parts := append([]string{prompt}, mid...)
				prompt = strings.Join(parts, "\n\n")
			}
		} else {
			h.Notify(LevelWarning, fmt.Sprintf("%s: switching %s → %s (%s)", stageTitle(stage, live), current, next, why))
			if err := h.setTurnModel(ctx, session, next); err != nil {
				h.Notify(LevelWarning, fmt.Sprintf("%s: %s", next, err))
				break
			}
		}
		stop, promptErr = session.Prompt(h.metricsCtx(h.accountCtx(ctx)), h.promptBlocks(ctx, prompt, images))
		terminate = h.queue.TakeTerminate()
		violation = h.queue.TakeViolation()
		aborted = h.queue.TakeAborted() || aborted
		message = session.ErrorMessage()
		reason = mapStop(stop, promptErr, message, terminate, violation)
	}
	h.reviewGuard(violation)
	h.queue.SetLastStop(reason)
	h.endPrompt()
	h.enqueueNotice(ctx)
	awaiting := h.awaitingJobs()
	if ctx.Err() == nil && !h.hasPendingPrompt() && !awaiting {
		h.driver.OnAgentSettled(ctx, adapter.SettledEvent{Aborted: aborted})
	}
	if promptErr == nil && stop == acp.StopEndTurn && !aborted && !h.hasPendingPrompt() && !awaiting {
		reply := session.LastAssistantText()
		h.goOnAlone(reply)
		h.keepSecretsOutOfChat(reply)
	}
	h.learnFromTurn()
	h.maybeConsolidateMemory()
	return nil
}

// followSettings brings the open session in line with settings changed since
// it started, before its next turn: a changed lead pool moves it to the
// pool's first usable model, and the thinking level follows the default
// unless the run chose its own. It returns the session to prompt.
func (h *Host) followSettings(ctx context.Context, session *agent.Session) *agent.Session {
	list := h.leadList()
	if h.sess.poolChanged(list) {
		if next, ok := h.firstUsable(list); ok && !session.Runs(next) {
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

// missedBridge says session's agent never called one of endmin's tools. No
// stage can end without one, so its driver did not give them to the model.
// An agent with tools of its own may work a turn before it needs ours.
func (h *Host) missedBridge(session *agent.Session) bool {
	if h.apiSession() || h.nativeTools() && h.queue.ToolCount() > 0 {
		return false
	}
	reached, _ := h.bridgeReached.Load().(string)
	return reached != session.ID()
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
	h.queue.BeginPrompt(session)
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
	h.lost(previous)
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
	if block := h.standingReminder(h.agentSession(), func(string) bool { return true }); block != "" {
		parts = append(parts, block)
	}
	h.resetMemory()
	return h.withMemory(prompt.Content(strings.Join(parts, "\n\n")), nil).String()
}

func (h *Host) replaceFailedSession(ctx context.Context) (*agent.Session, error) {
	previous := h.SessionID()
	h.emitError(previous, "previous session ended after cancel timeout; continuing in a new session")
	h.lost(previous)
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
	for _, job := range h.jobs.All() {
		toolbridge.Defer(bridgeHost{h: h}, job)
	}
	h.queue.EndPrompt()
}

func (h *Host) finishJob(job, tool string, result mcp.Result) {
	session := h.SessionID()
	if shown := h.jobShown.Load(); shown != nil {
		(*shown)(job, session, result.IsError, result.Text)
	}
	result = h.fit(h.driverCtx, tool, result)
	h.enqueue(conversation.Item{Text: result.Text, Images: result.Images, Governance: true, Job: job, JobTool: tool})
}

func (h *Host) takeFinishedJob(job string) (mcp.Result, bool) {
	item, ok := h.queue.TakeJob(job)
	return mcp.Result{Text: item.Text, Images: item.Images}, ok
}

func (h *Host) awaitingJobs() bool {
	return h.jobs.Pending() != nil
}

// backgroundJobs are the tools whose results the agent is still owed: those
// that run in the background now, and those that finished but whose result
// waits in the queue. A restart loses both.
func (h *Host) backgroundJobs() []string {
	var ids, tools []string
	for _, job := range h.jobs.All() {
		select {
		case <-job.Done:
			if !job.Deferred() {
				continue
			}
		default:
		}
		ids, tools = append(ids, job.ID), append(tools, job.Tool)
	}
	for _, item := range h.queue.JobResults() {
		if !slices.Contains(ids, item.Job) {
			ids, tools = append(ids, item.Job), append(tools, item.JobTool)
		}
	}
	return tools
}

var lostJobs = prompt.New("core/lostJobs", "The daemon restarted while these tools ran in the background, so their results will never come: {{.Jobs}}. Check what they finished in the workspace, then start again what is still needed.", "Jobs")

func (h *Host) cancelActive() error {
	session, prompting := h.queue.ActiveState()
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

// workDirs are the run's directories besides its working directory: its own
// and those of the add_dirs setting as it is now.
func (h *Host) workDirs() []string {
	dirs := slices.Clone(h.opts.AddDirs)
	if h.opts.AddDirsNow != nil {
		dirs = append(dirs, h.opts.AddDirsNow()...)
	}
	return fspath.NormalizeDirs(dirs)
}

// sessionDirs are the directories an agent session may use besides the
// working directory: the work directories and the agent directory.
func (h *Host) sessionDirs() []string {
	return fspath.NormalizeDirs(append(h.workDirs(), h.opts.AgentDir))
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
	h.workspaces = newWorkspaceSets(h.log, h.opts.Cwd, h.opts.AgentDir, dirs, guardMode, h.outsideGate, guard.Ask(h), h.background)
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
	return policy.DecodeInput(raw)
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
	EventUserMessage    agent.EventType = runs.EventUserMessage
	EventOutputRejected agent.EventType = coding.EventOutputRejected
	EventOutputAccepted agent.EventType = coding.EventOutputAccepted
	EventVerdict        agent.EventType = coding.EventVerdict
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

func (h *Host) resumeRun(ctx context.Context) error {
	if h.resume == nil {
		return nil
	}
	h.settleLeases(ctx)
	before := h.SessionID()
	// Without a session the driver starts its stage again and says so.
	if !h.resume.reattached && before != "" {
		if h.resume.recovered {
			h.Notify(LevelInfo, "Restored the conversation in a new agent session, with the record of the one before.")
		} else {
			h.Notify(LevelWarning, "could not reattach the agent session; continuing in a new one")
		}
	}
	// A workflow that lost its session carries on from what was kept, as
	// after a call, unless it starts its stage again itself; one that waited
	// for a call that never started is told so.
	if top := h.stack.top(); !h.resume.reattached && !top.isHome() {
		if lost := lostCall(h.resume.items, top.runID); lost != nil || !h.driver.RestoresSession() {
			return h.carryOn(ctx, top, lost, nil, true)
		}
	}
	cont := h.driver.OnResume(ctx, adapter.ResumeEvent{Reattached: h.resume.reattached, Interrupted: h.resume.interrupted})
	if h.SessionID() == "" {
		// The driver did not start its stage again after all.
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{Entries: h.sess.snapshot().Entries}); err != nil {
			return err
		}
	}
	if len(h.resume.jobs) > 0 {
		h.SendUserMessage(lostJobs.With(map[string]any{"Jobs": strings.Join(h.resume.jobs, ", ")}).String(), spec.SendOpts{})
	} else if cont {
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

type Entry = runs.Entry
type Resume = runs.Resume
type Checkpoint = runs.Checkpoint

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
		Jobs:        resume.Jobs,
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

type uiNotify struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type uiStatus struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

type uiWidget = runs.Widget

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
	answer, ok := h.requestUI(ctx, uiSelect, func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: uiSelect, Title: title, Options: append([]string(nil), options...), Cursor: cursor, Sensitive: ctx.Value(aboutSecret{}) != nil}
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
	defer base.Waiting(ctx)()
	timer := time.NewTimer(h.opts.UITimeout)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return uiAnswer{}, false
		}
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

type policyHost struct {
	h *Host
}

func (p policyHost) MarkPermission(callID string) { p.h.markPermission(callID) }

func (p policyHost) RecordPolicyBlock(name, reason string) {
	p.h.recordEvent(metrics.EventPolicyBlock, name, reason)
}

func (p policyHost) Away() bool { return p.h.Away() }

func (p policyHost) DecidePermission(ctx context.Context, req agent.PermissionRequest) agent.Decision {
	return p.h.decidePermission(ctx, req)
}

func (p policyHost) PastEnd() (string, bool) { return p.h.pastEnd() }

func (p policyHost) FailFallback(profile *agent.AgyProfile, tool string) {
	p.h.failFallback(p.h.SessionID(), profile, tool)
}

func (p policyHost) ToolKnown(name string) bool  { return p.h.toolKnown(name) }
func (p policyHost) ToolActive(name string) bool { return p.h.toolActive(name) }

func (p policyHost) InactiveTool(name string) string { return p.h.inactiveTool(name) }

func (p policyHost) PathAllowed(ctx context.Context, path string, mode guard.Access) error {
	return p.h.pathAllowed(ctx, path, mode)
}

func (p policyHost) OnToolCall(ctx context.Context, event adapter.ToolCallEvent) *adapter.Block {
	if p.h.driver == nil {
		return nil
	}
	block, _ := p.h.driver.OnToolCall(ctx, event)
	return block
}

func (p policyHost) Cwd() string { return p.h.Cwd() }

func (p policyHost) Tools() policy.Tools { return p.h.bridgeToolCatalog() }

func (h *Host) bridgeToolCatalog() policy.Tools {
	types := h.Types()
	return policy.Tools{Bridge: append(bridgeToolNames(types), mcp.LoadToolName, mcp.RunToolName), Types: typeToolNames(types)}
}

func (h *Host) stagePolicy(profile *agent.AgyProfile) *policy.StagePolicy {
	return policy.New(policyHost{h: h}, profile)
}

const governancePrefix = "The %s call was blocked by the %s workflow: %s. Continue the current stage within its rules."

func (h *Host) pathAllowed(ctx context.Context, path string, mode guard.Access) error {
	if path == "" {
		return nil
	}
	cwd, dirs := h.opts.Cwd, h.workDirs()
	candidate := fspath.ExpandHome(path)
	if !filepath.IsAbs(candidate) {
		if runtime.GOOS == "windows" && policy.RootedLikeUnix(candidate) {
			candidate = filepath.Join(filepath.VolumeName(cwd)+string(filepath.Separator), candidate)
		} else {
			candidate = filepath.Join(cwd, candidate)
		}
	}
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	resolved := fspath.ResolveLenient(absolute)
	for i := -1; i < len(dirs); i++ {
		root := cwd
		if i >= 0 {
			root = dirs[i]
		}
		rootResolved := fspath.ResolveLenient(root)
		if fspath.Within(rootResolved, resolved) {
			return nil
		}
	}
	if mode == guard.ReadAccess && (h.agyOwned(resolved) || h.Contains(resolved)) {
		return nil
	}
	return h.outsideGate(ctx, resolved, mode)
}

func (h *Host) watch(sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			h.observe(event)
		case <-h.driverCtx.Done():
			return
		}
	}
}

func (h *Host) observe(event agent.Event) {
	if event.SessionID != "" && event.SessionID != h.SessionID() {
		return
	}
	if h.meter.Observe(event, h.sess.desiredModel(), time.Now()) {
		h.statusChanged()
	}
	h.notePermission(event)
	h.observeNativeCall(event)
	h.inTurnMu.Lock()
	if h.inTurn.firstOut.IsZero() && !h.inTurn.started.IsZero() && agentOutput(event.Type) {
		h.inTurn.firstOut = time.Now()
	}
	h.inTurnMu.Unlock()
	if event.Type == agent.EventMessageChunk {
		if chunk, ok := event.Data.(agent.TextChunk); ok && chunk.Content.Type == "text" {
			h.recordReply(chunk.Content.Text)
		}
		return
	}
	switch event.Type {
	case agent.EventTurnStart:
		h.inTurnMu.Lock()
		h.inTurn = turnUsage{started: time.Now()}
		h.inTurnMu.Unlock()
	case agent.EventTurnEnd:
		// The reply ends with its turn's events, which come in order; the
		// prompt's call can return before the last of them.
		h.stack.log.EndReply()
		h.recordTurnEnd(event)
		end, ok := event.Data.(agent.TurnEnd)
		h.inTurnMu.Lock()
		turn := h.inTurn
		h.inTurn = turnUsage{}
		h.inTurnMu.Unlock()
		if ok && end.Usage != nil && !turn.metered && !h.apiSession() {
			h.recordTurnUsage(*end.Usage, turn)
		}
	case agent.EventUsage:
		usage, ok := event.Data.(acp.UsageUpdate)
		if !ok || usage.Meta == nil {
			return
		}
		h.driver.OnUsage(h.driverCtx, adapter.UsageEvent{PromptTokens: usage.Meta.PromptTokens, CompletionTokens: usage.Meta.CompletionTokens, ContextWindow: usage.Size})
		if usage.Meta.PromptTokens+usage.Meta.CompletionTokens > 0 && !h.apiSession() {
			h.inTurnMu.Lock()
			h.inTurn.metered = true
			h.inTurnMu.Unlock()
			h.recordUsage(usage)
		}
		return
	}
	var call acp.ToolCallUpdate
	switch event.Type {
	case agent.EventToolCall, agent.EventToolCallUpdate:
		value, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			return
		}
		call = value
		h.queue.CountTool()
		if call.Status == acp.ToolStatusCompleted {
			h.away.ToolRan()
		}
	default:
		return
	}
	if call.ToolCallID == "" || h.permissionSeen(call.ToolCallID) {
		return
	}
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := policy.BridgeCall(call, h.bridgeToolCatalog()); bridge {
		return
	}
	profile := h.profileFor(event.SessionID)
	if profile != nil {
		if policy.ResidualAgyTool(call) != "" {
			return
		}
		name, native := policy.NativeAgyTool(call)
		if !native {
			h.log.Debug("workflow: unrecognised tool call", "name", call.Name, "title", call.Title, "kind", call.Kind)
			return
		}
		h.failFallback(event.SessionID, profile, name)
		return
	}
	stage := h.stagePolicy(profile)
	decision := stage.Check(h.driverCtx, call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	name, _ := policy.CanonicalCall(call)
	if !h.opts.BypassToolGuard {
		h.queue.SetViolation()
		h.blockNotice(event.SessionID, name, decision.Reason)
		h.spawn(h.cancelTurn)
	}
	h.emit(EventPolicyViolation, event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	h.recordEvent(metrics.EventPolicyBlock, name, decision.Reason)
}

func (h *Host) apiSession() bool {
	if reg := h.opts.Registry; reg != nil {
		if backend, _, err := reg.Resolve(h.sess.desiredModel()); err == nil {
			return backend.Kind() == agent.KindAPI
		}
	}
	return h.activeRuntime().runtimeKey() == "api"
}

func (h *Host) recordUsage(usage acp.UsageUpdate) {
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	h.recorder().RecordCall(ctx, h.usageCallRecord(h.sess.desiredModel(), usage))
}

type turnUsage struct {
	started  time.Time
	firstOut time.Time
	metered  bool
}

func (t turnUsage) ttft() time.Duration {
	if t.firstOut.IsZero() {
		return 0
	}
	return t.firstOut.Sub(t.started)
}

func agentOutput(kind agent.EventType) bool {
	switch kind {
	case agent.EventMessageChunk, agent.EventThoughtChunk, agent.EventToolCall:
		return true
	}
	return false
}

func (h *Host) recordTurnUsage(usage acp.PromptUsage, turn turnUsage) {
	ctx := metrics.WithScope(h.metricsCtx(h.driverCtx), metrics.CallScope{Operation: "chat"})
	provider, id := h.model()
	if record, ok := turnCallRecord(provider, id, usage, turn); ok {
		h.recorder().RecordCall(ctx, record)
	}
}

func turnCallRecord(provider, id string, usage acp.PromptUsage, turn turnUsage) (metrics.CallRecord, bool) {
	if usage.InputTokens+usage.OutputTokens+usage.CachedReadTokens == 0 {
		return metrics.CallRecord{}, false
	}
	return metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.InputTokens + usage.CachedReadTokens,
		CompletionTokens: usage.OutputTokens,
		ReasoningTokens:  usage.ThoughtTokens,
		CacheReadTokens:  usage.CachedReadTokens,
		CacheWriteTokens: usage.CachedWriteTokens,
		Duration:         time.Since(turn.started),
		TTFT:             turn.ttft(),
	}, true
}

func (h *Host) usageCallRecord(model string, usage acp.UsageUpdate) metrics.CallRecord {
	provider, id := h.modelRef(model)
	return metrics.CallRecord{
		Provider:         provider,
		RequestModel:     id,
		PromptTokens:     usage.Meta.PromptTokens,
		CompletionTokens: usage.Meta.CompletionTokens,
		ReasoningTokens:  usage.Meta.ReasoningTokens,
		CacheReadTokens:  usage.Meta.CacheReadTokens,
		CacheWriteTokens: usage.Meta.CacheWriteTokens,
		ContextWindow:    int(usage.Size),
	}
}

func (h *Host) failFallback(sessionID string, profile *agent.AgyProfile, tool string) {
	if profile == nil {
		return
	}
	reason := "native tool " + tool
	h.fallbackOnce.Do(func() {
		h.emit(EventAgentFallback, sessionID, AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: reason})
		h.emitError(sessionID, fmt.Sprintf("%s: %s", agent.ErrAgyAgentFallback.Error(), reason))
		h.spawn(h.cancelTurn)
		if h.driverCancel != nil {
			h.driverCancel()
		}
	})
}

func (h *Host) blockNotice(sessionID, tool, reason string) {
	notice := fmt.Sprintf(governancePrefix, tool, h.driver.TypeName(), reason)
	if over := h.queue.GuardBlocked(notice); over {
		h.emitError(sessionID, fmt.Sprintf("workflow: tool guard stopped re-prompting after %s was blocked again", tool))
	}
}

func (h *Host) reviewGuard(violation bool) {
	h.queue.ReviewGuard(violation)
}

func (h *Host) enqueueNotice(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	notice := h.queue.TakeNotice()
	if notice == "" {
		return
	}
	h.enqueue(conversation.Item{Text: notice, Governance: true})
}

func (h *Host) hasPendingPrompt() bool {
	return h.queue.HasPendingPrompt()
}

func (h *Host) Away() bool {
	return h.away.On()
}

func (h *Host) ends() <-chan struct{} {
	return h.away.Ends()
}

func (h *Host) begins() <-chan struct{} {
	return h.away.Begins()
}

type (
	forUser     struct{}
	aboutSecret struct{}
)

func askUser(ctx context.Context) context.Context { return context.WithValue(ctx, forUser{}, true) }

func (h *Host) answersItself(ctx context.Context) bool {
	return ctx.Value(forUser{}) == nil && h.Away()
}

func (h *Host) requestAway(args string) {
	next, err := away.Parse(args, away.Command{On: h.Away(), Limit: h.awayRisk()})
	if err != nil {
		h.Notify(LevelWarning, away.Usage)
		return
	}
	h.setAway(next.On, next.Limit)
}

func (h *Host) awayRisk() risk.Level {
	if h.opts.AwayRisk != nil {
		if level, err := risk.Parse(h.opts.AwayRisk()); err == nil {
			return level
		}
	}
	return risk.High
}

// restoreAway puts a session back in the mode it was in. The user knows it, so
// only the status says it.
func (h *Host) restoreAway(args string) {
	if next, err := away.Parse(args, away.Command{Limit: h.awayRisk()}); err == nil && next.On {
		h.away.Set(true, next.Limit)
		h.SetStatus(CmdAway, fmt.Sprintf(away.StatusFmt, next.Limit))
		h.noteAwayChange(true)
	}
}

func (h *Host) setAway(on bool, limit risk.Level) {
	t := h.away.Set(on, limit)
	if on {
		h.SetStatus(CmdAway, fmt.Sprintf(away.StatusFmt, limit))
		h.Notify(LevelInfo, fmt.Sprintf(away.OnFmt, limit, limit.Covers()))
	} else {
		h.SetStatus(CmdAway, "")
		h.Notify(LevelInfo, away.Report(t.Decided, t.Missed, t.Hidden, CmdSecrets))
	}
	if !t.Changed {
		return
	}
	for _, prompt := range t.Open {
		h.spawn(func() { h.answerPermission(h.driverCtx, prompt) })
	}
	if on && !h.queue.IsIdle() {
		h.notesMu.Lock()
		h.awayNote, h.awayTold = "", true
		h.notesMu.Unlock()
		h.tellModel(strings.TrimSpace(away.Note))
		return
	}
	h.noteAwayChange(on)
}

func (h *Host) noteAwayChange(on bool) {
	h.notesMu.Lock()
	defer h.notesMu.Unlock()
	h.awayNote = ""
	if on != h.awayTold {
		h.awayNote = strings.TrimSpace(map[bool]string{true: away.Note, false: away.BackNote}[on]) + "\n\n"
	}
}

func (h *Host) tellModel(text string) {
	h.notesMu.Lock()
	defer h.notesMu.Unlock()
	if h.queue.IsIdle() {
		h.notes += text + "\n\n"
		return
	}
	h.told += text + "\n\n"
}

func (h *Host) awayLimit() risk.Level {
	return h.away.Limit()
}

func (h *Host) leftToModel() string {
	limit := h.awayLimit()
	return fmt.Sprintf(away.Decide, limit, limit.Covers())
}

func (h *Host) noteAway() {
	if !h.Away() {
		return
	}
	note := strings.TrimSpace(away.Note) + "\n\n"
	h.notesMu.Lock()
	if !strings.Contains(h.notes, note) {
		h.notes += note
	}
	h.notesMu.Unlock()
}

func (h *Host) answerForUser(ctx context.Context, request uiRequest) (uiAnswer, bool) {
	back := h.ends()
	if !h.Away() {
		return uiAnswer{}, false
	}
	about := base.Clip(request.Title, away.TitleClip)
	if ctx.Value(aboutSecret{}) != nil {
		h.away.HideSecret()
		return uiAnswer{}, false
	}
	if request.Kind != uiSelect || len(request.Options) == 0 {
		if request.Kind == "secret" {
			h.missed(about + ": needs a secret")
		}
		return uiAnswer{}, false
	}
	if level := risk.Of(ctx); level > h.awayLimit() {
		h.missed(fmt.Sprintf("%s: %s risk", about, level))
		h.tellModel(fmt.Sprintf(away.Risky, about, level, h.awayLimit()))
		return uiAnswer{}, false
	}
	key := request.Title + "\x00" + strings.Join(request.Options, "\x00")
	if h.away.Ask(key) {
		h.decided(fmt.Sprintf("“%s”: not answered, as it was asked %d times before", about, away.Same))
		return uiAnswer{}, false
	}
	askCtx, stop := context.WithCancel(ctx)
	var watcher sync.WaitGroup
	watcher.Add(1)
	go func() {
		defer watcher.Done()
		select {
		case <-back:
			stop()
		case <-askCtx.Done():
		}
	}()
	defer func() {
		stop()
		watcher.Wait()
	}()
	choice, reason, err := h.askPrimary(askCtx, request)
	select {
	case <-back:
		return uiAnswer{}, false
	default:
	}
	if err != nil {
		if ctx.Err() == nil {
			h.decided(fmt.Sprintf("“%s”: not answered, %v", about, err))
		}
		return uiAnswer{}, false
	}
	h.decided(fmt.Sprintf("“%s”: %s. %s", about, request.Options[choice], strings.TrimSpace(reason)))
	return uiAnswer{value: request.Options[choice], ok: true, byModel: true}, true
}

func (h *Host) decided(line string) {
	h.Notify(LevelInfo, "While you are away: "+line)
	h.away.Decided(line)
}

func (h *Host) missed(about string) {
	if !h.away.Missed(about) {
		return
	}
	h.Notify(LevelWarning, "While you are away, left for you: "+about+".")
}

func (h *Host) askPrimary(ctx context.Context, request uiRequest) (choice int, reason string, err error) {
	ctx, cancel := context.WithTimeout(ctx, away.Timeout)
	defer cancel()
	var text base.TextBuffer
	if said := h.stack.log.Render(); said != "" {
		text.Add(said + "\n\n")
	}
	if asked := h.lastRequest.Load(); asked != nil {
		text.Add("<request>\n" + base.ClipBytes(asked.text, away.Request) + "\n</request>\n\n")
	}
	text.Addf("The user accepts up to %s risk while they are away, which the harness has checked this question against.\n\n", h.awayLimit())
	text.Add("<question>\n" + base.ClipBytes(request.Title, away.Question) + "\n</question>\n\nThe options:\n")
	for i, option := range request.Options {
		text.Addf("%d. %s\n", i+1, option)
	}
	models := h.leadList()
	if key := h.Current().ModelKey(); key != "" {
		models = append([]string{key}, slices.DeleteFunc(models, func(m string) bool { return m == key })...)
	}
	err = away.ErrAnswer
	for _, model := range models {
		provider, id, ok := strings.Cut(model, "/")
		if !ok || spec.IsPattern(model) {
			continue
		}
		response, askErr := h.Complete(ctx, spec.CompleteRequest{
			Model:          spec.ModelRef{Provider: provider, ID: id},
			SystemPrompt:   away.System.Text(),
			Messages:       []spec.Message{{Role: "user", Content: text.String()}},
			MaxTokens:      away.Reply,
			Reasoning:      "low",
			ResponseFormat: &spec.ResponseFormat{Type: "json_schema", Name: "answer", Schema: away.Schema, Strict: true},
		})
		if askErr != nil {
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			err = fmt.Errorf("%s: %w", model, askErr)
			continue
		}
		body := ""
		for _, block := range response.Content {
			body += block.Text
		}
		if choice, reason, parseErr := away.ParseAnswer(body, len(request.Options)); parseErr == nil {
			return choice, reason, nil
		}
		err = fmt.Errorf("%s: %w", model, away.ErrAnswer)
	}
	return 0, "", err
}

func (h *Host) decidePermission(ctx context.Context, req agent.PermissionRequest) agent.Decision {
	if h.allowsTool(ctx, req.Request.ToolCall) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	return policy.RejectDecision("the user is away, and this was refused in their place; do it another way or go on without")
}

func (h *Host) allowsTool(ctx context.Context, call acp.ToolCallUpdate) bool {
	const allow, refuse = "Allow it", "Refuse it"
	title := fmt.Sprintf("The agent wants to use a tool (%s): %s\n\n%s", call.Kind, call.Title, base.ClipBytes(string(call.RawInput), away.Question/2))
	level := risk.Medium
	if call.Kind == acp.ToolKindDelete {
		level = risk.High
	}
	if command := policy.ShellCommandOf(call); command != "" {
		level = max(level, shell.Assess(shell.Sh, command, shell.Where{Root: h.Cwd()}).Level)
	}
	answer, ok := h.Select(risk.With(ctx, level), title, []string{allow, refuse})
	return ok && answer == allow
}

func (h *Host) notePermission(event agent.Event) {
	if note := h.away.NotePermission(event); note.Safer {
		h.tellModel(fmt.Sprintf(away.SaferTool, note.Title, risk.SaferWay))
	}
}

func (h *Host) answerPermission(ctx context.Context, prompt agent.PermissionPrompt) {
	allowed := h.allowsTool(ctx, prompt.ToolCall)
	option := ""
	for _, o := range prompt.Options {
		if allowed && o.Kind == acp.PermissionAllowOnce || !allowed && acp.IsRejectKind(o.Kind) {
			option = o.OptionID
			break
		}
	}
	for _, hr := range h.allRuntimes() {
		if rt := hr.runtime(); rt != nil && rt.RespondPermission(prompt.RequestID, option) == nil {
			return
		}
	}
}

func (h *Host) goOnAlone(reply string) {
	if !away.EndsWithQuestion(reply) {
		return
	}
	if h.away.TakeNudge() {
		h.enqueue(conversation.Item{Text: away.Nudge, Governance: true})
	}
}

func (h *Host) addNote(text string) {
	h.notesMu.Lock()
	h.notes += text
	h.notesMu.Unlock()
}

func (h *Host) takeNotes() string {
	h.notesMu.Lock()
	defer h.notesMu.Unlock()
	notes := h.awayNote + h.told + h.notes
	if h.awayNote != "" {
		h.awayTold = !h.awayTold
	}
	h.notes, h.told, h.awayNote = "", "", ""
	return notes
}

type learningAdapter struct{ h *Host }

func (a learningAdapter) Cwd() string { return a.h.Cwd() }

func (a learningAdapter) SessionID() string { return a.h.SessionID() }

func (a learningAdapter) HasUI() bool { return a.h.HasUI() }

func (a learningAdapter) EmitError(sessionID, message string) { a.h.emitError(sessionID, message) }

func (a learningAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a learningAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a learningAdapter) ForUser(ctx context.Context) context.Context { return askUser(ctx) }

func (a learningAdapter) MemoryStore() *memory.Store { return a.h.mem }

func (a learningAdapter) SetLedger(ledger *edit.Ledger) { a.h.files.Store(ledger) }

func (a learningAdapter) Setting(key string) string {
	if a.h.opts.Setting == nil {
		return ""
	}
	return a.h.opts.Setting(key)
}

func (a learningAdapter) Listener() *learning.Listener { return &a.h.listener }

func (a learningAdapter) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a learningAdapter) DriverContext() context.Context { return a.h.driverCtx }

func (a learningAdapter) Logger() *slog.Logger { return a.h.log }

func (a learningAdapter) Now() time.Time { return a.h.now() }

func (a learningAdapter) Models() spec.Models { return a.h }

func (a learningAdapter) ModelConfig() spec.ModelConfig { return a.h.models() }

func (a learningAdapter) Conversation() string { return a.h.stack.log.Render() }

func (a learningAdapter) ToModelText(ctx context.Context, text string) string {
	return a.h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
}

func (a learningAdapter) Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	return a.h.Complete(ctx, req)
}

type insightsHost struct{ h *Host }

func (a insightsHost) SessionID() string { return a.h.SessionID() }

func (a insightsHost) StageMarker() (spec.Marker, bool) { return a.h.StageMarker() }

func (a insightsHost) Cwd() string { return a.h.Cwd() }

func (a insightsHost) DriverContext() context.Context { return a.h.driverCtx }

func (a insightsHost) WorkflowType() string { return a.h.WorkflowType() }

func (a insightsHost) DesiredModel() string { return a.h.sess.desiredModel() }

func (a insightsHost) Registry() *agent.BackendRegistry { return a.h.opts.Registry }

func (a insightsHost) APISession() bool { return a.h.apiSession() }

func (a insightsHost) Recorder() telemetry.Recorder { return a.h.recorder() }

func (a insightsHost) BridgeTools() policy.Tools { return a.h.bridgeToolCatalog() }

func (h *Host) liveScope() metrics.CallScope { return h.insights.LiveScope() }

func (h *Host) metricsCtx(ctx context.Context) context.Context { return h.insights.MetricsCtx(ctx) }

func (h *Host) model() (string, string) { return h.insights.Model() }

func (h *Host) modelRef(model string) (string, string) { return h.insights.ModelRef(model) }

func (h *Host) recordEvent(kind, subject, detail string) {
	h.insights.RecordEvent(kind, subject, detail)
}

func (h *Host) recordTool(name string, args []byte, failed bool, started time.Time, resultBytes int) {
	h.bridgeReached.Store(h.SessionID())
	h.insights.RecordTool(name, args, failed, started, resultBytes)
}

func (h *Host) recordWorkflowEvent(data any) { h.insights.RecordWorkflowEvent(data) }

func (h *Host) observeNativeCall(event agent.Event) { h.insights.ObserveNativeCall(event) }

func (h *Host) recordTurnEnd(event agent.Event) { h.insights.RecordTurnEnd(event) }

func (h *Host) resetMemory() { h.learner.Reset() }

func (h *Host) withMemory(base prompt.Text, paths []string) prompt.Text {
	return h.learner.WithMemory(base, paths)
}

func (h *Host) memoryReminder(session *agent.Session, toolName string, args json.RawMessage) string {
	return h.learner.Reminder(session, toolName, args)
}

func (h *Host) resetStanding() {
	h.standing.Reset(len(h.CustomEntries(endminworkflow.StageStartedType)) > 0 || len(h.steeredInStage()) > 0)
}

func (h *Host) standingReminder(session *agent.Session, fits func(string) bool) string {
	marker, _ := endminworkflow.StageMarker(h)
	scope := standing.Scope{RunID: marker.ID, Stage: marker.Stage}
	if session != nil {
		scope.Compaction = session.CompactionGen()
	}
	return h.standing.Claim(scope, func() string {
		text, err := h.driver.WorkingContext(h.driverCtx, h.steeredInStage())
		if err != nil {
			h.log.Warn("workflow: read where the run stands", "error", err)
		}
		return text
	}, fits)
}

func (h *Host) steeredInStage() []working.Correction {
	marker, ok := endminworkflow.StageMarker(h)
	if !ok || h.homeInFront() {
		return nil
	}
	stage := stageLabel(marker.Stage, true)
	var said []working.Correction
	for _, item := range h.stack.log.Items() {
		if item.Kind == transcript.Steered && item.RunID == marker.ID && item.Stage == stage {
			said = append(said, working.Correction{At: item.Time, Attempt: item.Attempt, Text: item.Text})
		}
	}
	return said
}

func (h *Host) maybeConsolidateMemory() { h.learner.MaybeConsolidate() }

func (h *Host) requestMemory() { h.learner.Request() }

func (h *Host) learnFromTurn() { h.learner.LearnFromTurn() }

func (h *Host) learn(ctx context.Context, heard []string) error { return h.learner.Learn(ctx, heard) }

func (h *Host) memoryRules() []learning.ScopedRule { return h.learner.Rules() }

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

type undoAdapter struct{ h *Host }

func (a undoAdapter) Cwd() string { return a.h.opts.Cwd }

func (a undoAdapter) AgentDir() string { return a.h.opts.AgentDir }

func (a undoAdapter) Env() []string { return a.h.opts.Env }

func (a undoAdapter) WorkDirs() []string { return a.h.workDirs() }

func (a undoAdapter) Log() *slog.Logger { return a.h.log }

func (a undoAdapter) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a undoAdapter) ToolKnown(name string) bool { return a.h.toolKnown(name) }

func (a undoAdapter) DriverChanged(ctx context.Context, tool string, args json.RawMessage, changed []string) ([]string, string) {
	input, err := decodeInput(args)
	if err != nil {
		input = nil
	}
	return a.h.driver.Changed(ctx, adapter.ToolCallEvent{ToolName: workspaceCanonical(tool), Input: input}, changed)
}

func (a undoAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a undoAdapter) SessionID() string { return a.h.SessionID() }

func (a undoAdapter) LastRequest() (string, string, bool) {
	req := a.h.lastRequest.Load()
	if req == nil {
		return "", "", false
	}
	return req.id, req.text, true
}

func (a undoAdapter) HasUI() bool { return a.h.HasUI() }

func (a undoAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a undoAdapter) Busy() bool { return a.h.queue.Busy() || a.h.jobs.Pending() != nil }

func (a undoAdapter) Editor(ctx context.Context, title, content string) {
	a.h.Editor(ctx, title, content)
}

func (a undoAdapter) Enqueue(fn func(context.Context) error) {
	a.h.enqueue(conversation.Item{Do: fn})
}

func (a undoAdapter) AddNote(text string) { a.h.addNote(text) }

func (a undoAdapter) EmitError(sessionID, message string) { a.h.emitError(sessionID, message) }

func (a undoAdapter) UserContext() context.Context { return askUser(a.h.driverCtx) }

type guideAdapter struct{ h *Host }

func (a guideAdapter) SessionID() string { return a.h.SessionID() }

func (a guideAdapter) HasUI() bool { return a.h.HasUI() }

func (a guideAdapter) Away() bool { return a.h.Away() }

func (a guideAdapter) TypeName() string { return a.h.driver.TypeName() }

func (a guideAdapter) TypeHasCommand(name string) bool { return a.h.typeHasCommand(name) }

func (a guideAdapter) IsCommand(text string) bool { _, _, ok := parseCommand(text); return ok }

func (a guideAdapter) UserContext() context.Context { return askUser(a.h.driverCtx) }

func (a guideAdapter) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a guideAdapter) EmitError(sessionID, message string) { a.h.emitError(sessionID, message) }

func (a guideAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a guideAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a guideAdapter) SelectAt(ctx context.Context, title string, options []string, cursor string) (string, bool) {
	return a.h.selectAt(ctx, title, options, cursor)
}

func (a guideAdapter) RequestEditor(ctx context.Context, title, content string) (string, bool) {
	answer, ok := a.h.requestUI(ctx, "editor", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "editor", Title: title, Content: content}
	})
	return answer.value, ok && answer.ok
}

func (a guideAdapter) RecordSkillInvoked(name string) {
	a.h.recordEvent(metrics.EventSkillInvoked, name, "")
}

func (a guideAdapter) Types() []adapter.Type { return a.h.Types() }

func (a guideAdapter) SkillKeeper() *skillsource.Keeper { return a.h.opts.SkillSources }

func (a guideAdapter) LastRequest() (string, string, bool) {
	req := a.h.lastRequest.Load()
	if req == nil {
		return "", "", false
	}
	return req.id, req.text, true
}
