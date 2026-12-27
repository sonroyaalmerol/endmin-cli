package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	leasetools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/leases"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/catalog"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/history"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/housekeeping"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/quota"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

const (
	DeliverAsSteer    = "steer"
	DeliverAsFollowUp = "followUp"
)

const (
	StatusRunning = "running"
	StatusIdle    = "idle"
	StatusClosed  = "closed"
	StatusFailed  = "failed"
)

const closeTimeout = 5 * time.Second

const logErrorKey = "error"

type RunInfo = runs.RunInfo
type RunNotice = runs.RunNotice
type StoredRun = runs.StoredRun

const (
	RunStarted = runs.RunStarted
	RunClosed  = runs.RunClosed
)

type Task struct {
	Text         string   `json:"text"`
	Cwd          string   `json:"cwd,omitempty"`
	AddDirs      []string `json:"addDirs,omitempty"`
	Model        string   `json:"model,omitempty"`
	Pin          string   `json:"pin,omitempty"`
	Effort       string   `json:"effort,omitempty"`
	Resume       *Resume  `json:"resume,omitempty"`
	WorkflowType string   `json:"workflowType,omitempty"`
	// Interactive says someone is there to answer questions: the frontend
	// shows ui_request events and answers them with RespondUI. Without it
	// every question, approval and secret prompt is refused at once.
	Interactive bool `json:"interactive,omitempty"`
	// Away starts the session with /afk on.
	// It is "on", or the risk to accept.
	Away string `json:"away,omitempty"`
	// Images go with Text, such as a screenshot the user pasted.
	Images []llm.Image `json:"-"`
	// Files go with Text by reference; the agent reads what it needs.
	Files []Attachment `json:"-"`
}

type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Efforts are the effort levels the model offers, when its provider
	// lists them; empty means the usual ones.
	Efforts []string `json:"efforts,omitempty"`
}

type State struct {
	RunID    string    `json:"runId"`
	Status   string    `json:"status"`
	Workflow HostState `json:"workflow"`
	Activity Activity  `json:"activity"`
	Info     RunInfo   `json:"info"`
}

type Core struct {
	opts options

	mu       sync.Mutex
	runs     map[string]*Run
	order    []string
	closed   bool
	starting sync.WaitGroup
	accounts map[string]string
	notices  *pubsub.Bus[RunNotice]
	// stopFollow ends the runs following settings changes.
	stopFollow func()

	restoreMu sync.Mutex

	// agyCatalog is the single agy model catalog of this Core. It owns the
	// cached `agy models` result, so listing models must reuse this instance
	// instead of building a new catalog — and a new subprocess — per request.
	agyCatalogOnce sync.Once
	tidier         housekeeping.Tidier
	agyCatalog     *spec.AgyCatalog

	// quota caches each provider's quota report, so a footer refreshing
	// after every turn does not run the provider's usage command each time.
	quotaCache quota.Cache

	metrics        *metrics.Collector
	metricsStore   endminworkflow.Store
	metricsOpened  bool
	tracerProvider trace.TracerProvider
	shutdownTracer func(context.Context) error
}

type Quota = quota.Quota
type ProviderQuota = quota.ProviderQuota

// Quota reports the quota each model draws from. Models whose provider has
// no quota, or that match no quota group, are left out; a provider that fails
// does not hide the others, and its error is returned with what was found.
// fresh skips the cached reports.
func (c *Core) Quota(ctx context.Context, models []string, fresh bool) ([]Quota, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		return nil, err
	}
	return quota.ForModels(ctx, models, fresh, c.registry(cfg), c.quotaAccount, &c.quotaCache)
}

// ProviderQuota asks a provider what an account has left; an empty account
// is the one in use. fresh skips the cached report.
func (c *Core) ProviderQuota(ctx context.Context, provider, account string, fresh bool) (ProviderQuota, error) {
	if ctx == nil {
		return ProviderQuota{}, ErrNilContext
	}
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		return ProviderQuota{}, err
	}
	return quota.ForProvider(ctx, provider, account, fresh, c.registry(cfg), c.quotaAccount, &c.quotaCache)
}

func (c *Core) quotaAccount(provider string) string {
	choice := c.accountChoice(provider)
	source, ok := c.secrets().(llm.AccountSource)
	if !ok {
		return choice
	}
	return quota.Account(choice, source, provider)
}

func (c *Core) accountChoice(provider string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accounts[provider]
}

// Accounts are the accounts chosen for runs, by provider, where one other
// than the default is.
func (c *Core) Accounts() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.accounts)
}

// ContextWindow is the context window of model as the settings or models.dev
// know it; zero when neither does.
func (c *Core) ContextWindow(model string) int64 {
	cfg := spec.ModelConfig{}
	if c.opts.settings != nil {
		if live, err := c.modelConfig(); err == nil {
			cfg = live
		}
	}
	return int64(agent.ContextWindow(cfg, model))
}

func (c *Core) UseAccount(provider, account string) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return fmt.Errorf("%w: empty provider", ErrInvalidOption)
	}
	account = strings.TrimSpace(account)
	c.mu.Lock()
	old := c.accounts[provider]
	if account == "" {
		delete(c.accounts, provider)
	} else {
		if c.accounts == nil {
			c.accounts = map[string]string{}
		}
		c.accounts[provider] = account
	}
	runs := make([]*Run, 0, len(c.order))
	for _, id := range c.order {
		if run := c.runs[id]; run != nil && run.host != nil {
			runs = append(runs, run)
		}
	}
	c.mu.Unlock()
	for _, run := range runs {
		host := run.host
		host.setAccountChoice(provider, account)
		host.emit(EventAccountUpdate, host.SessionID(), AccountUpdate{Provider: provider, Account: account, From: old})
		if provider == spec.ProviderAntigravity && host.liveAgySession() {
			label := account
			if label == "" {
				label = "default"
			}
			host.Notify(LevelInfo, fmt.Sprintf("%s uses %s from /new on", provider, label))
		}
	}
	return nil
}

type Run struct {
	// runtimeSigns are the signs of life of the lead model's runtimes,
	// which can start before the host is there.
	runtimeSigns telemetry.Vitals
	id           string
	core         *Core
	host         *Host
	runtimes     []*agent.Runtime
	runtimeSub   []*agent.Subscription
	waits        *toolbridge.WaitFold
	bus          *pubsub.Bus[Event]
	sub          *pubsub.Subscription[Event]
	stop         context.CancelFunc
	model        string
	effort       string
	info         RunInfo
	title        string
	history      runs.History
	span         trace.Span

	wg sync.WaitGroup

	keepMu    sync.Mutex
	logClosed bool

	mu     sync.Mutex
	closed bool
	failed bool
}

func New(opts ...Option) (*Core, error) {
	cfg := options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.logger == nil {
		cfg.logger = slog.New(slog.DiscardHandler)
	}
	if cfg.agentDir == "" {
		dir, err := DefaultAgentDir()
		if err != nil {
			return nil, err
		}
		cfg.agentDir = dir
	}
	agentDir, err := filepath.Abs(cfg.agentDir)
	if err != nil {
		return nil, err
	}
	cfg.agentDir = agentDir
	if cfg.home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cfg.home = home
	}
	home, err := filepath.Abs(cfg.home)
	if err != nil {
		return nil, err
	}
	cfg.home = home
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		return nil, err
	}
	spill.Use(spill.Dir(filepath.Join(agentDir, "tmp", "spill")))
	for _, ext := range cfg.extensions {
		if ext == nil {
			return nil, ErrInvalidExtension
		}
		if strings.TrimSpace(ext.Name()) == "" {
			return nil, fmt.Errorf("%w: empty name", ErrInvalidExtension)
		}
	}
	if cfg.settings != nil {
		model, err := cfg.settings.MigrateLegacyDefaultModel()
		if err != nil {
			cfg.logger.Warn("settings: migrate default.model", logErrorKey, err)
		} else if model != "" {
			cfg.logger.Info("settings: migrated default.model into roles.primary", "model", model)
		}
	}
	var shutdownTracer func(context.Context) error
	if cfg.tracerProvider == nil {
		tp, shutdown, err := otelmetrics.Setup(context.Background())
		if err != nil {
			return nil, err
		}
		cfg.tracerProvider = tp
		shutdownTracer = shutdown
	}
	c := &Core{
		opts:           cfg,
		runs:           make(map[string]*Run),
		notices:        pubsub.New[RunNotice](0),
		tracerProvider: cfg.tracerProvider,
		shutdownTracer: shutdownTracer,
	}
	if cfg.metrics != nil {
		c.metrics = cfg.metrics
	} else {
		c.metricsStore = endminworkflow.New(cfg.agentDir, nil)
		c.metricsOpened = true
		c.metrics = metrics.NewCollector(metrics.WithPricing(cfg.pricing), metrics.WithRunWriter(c.metricsStore))
	}
	if cfg.settings != nil {
		c.stopFollow = cfg.settings.OnChange(c.settingsChanged)
	}
	return c, nil
}

// settingsChanged has every run follow the settings as they are now.
func (c *Core) settingsChanged() {
	for _, run := range c.Runs() {
		run.host.followSoon()
	}
}

// Metrics returns the collector that records token, cost and runtime telemetry.
func (c *Core) Metrics() *metrics.Collector {
	if c == nil {
		return nil
	}
	return c.metrics
}

// MetricHistory returns the metrics of every project recorded since since,
// for the insights; a zero since reads all that storage.keep_metrics kept.
func (c *Core) MetricHistory(since time.Time) ([]metrics.Envelope, error) {
	if c == nil || !c.metricsOpened {
		return nil, nil
	}
	return c.metricsStore.ReadMetricHistory(since)
}

// ListMetricRuns lists stored workflow run ids that can be replayed from disk.
func (c *Core) ListMetricRuns() ([]string, error) {
	if c == nil || !c.metricsOpened {
		return nil, nil
	}
	return c.metricsStore.ListRuns()
}

// ReadRunMetrics reads the persisted envelopes of a stored workflow run.
func (c *Core) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	if c == nil || !c.metricsOpened {
		return nil, nil
	}
	return c.metricsStore.ReadMetrics(runID)
}

func DefaultAgentDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("ENDMIN_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".endmin-cli"), nil
}

func MigrateRuns(agentDir string) error { return runs.Migrate(agentDir) }

type HistoryQuery = history.Query

func RenderHistory(agentDir string, q HistoryQuery) (string, error) {
	return history.Render(agentDir, q)
}

func (c *Core) StartRun(ctx context.Context, task Task) (*Run, error) {
	return c.startRun(ctx, task, nil)
}

// startRun starts a run, or with restore a kept one again.
func (c *Core) startRun(ctx context.Context, task Task, restore *restoring) (*Run, error) {
	text := strings.TrimSpace(task.Text)
	if text == "" && task.Resume == nil {
		return nil, ErrEmptyTask
	}
	if ctx == nil {
		return nil, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.tidier.Start(ctx, c.housekeeping())
	c.mu.Unlock()
	cwd, err := fspath.Cwd(task.Cwd)
	if err != nil {
		return nil, err
	}
	defaults := resolveRunDefaults(task, c.opts, c.settingValues())
	types, catalogErrs := typesFor(cwd)
	for _, err := range catalogErrs {
		c.opts.logger.Warn("core: workflow catalog", logErrorKey, err)
	}
	if _, err := lookupType(types, defaults.workflowType); err != nil {
		return nil, err
	}
	addDirs := defaults.addDirs
	ownDirs := fspath.NormalizeDirs(c.opts.addDirs, task.AddDirs)
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	run, err := c.newRun(runCtx, cwd, addDirs, defaults)
	if err != nil {
		runCancel()
		return nil, err
	}
	run.stop = runCancel
	run.info = RunInfo{Text: text, Cwd: cwd, AddDirs: slices.Clone(addDirs), Started: time.Now()}
	if restore != nil {
		run.id = restore.meta.ID
		run.info = restore.meta.Info
		run.title = restore.meta.Title
		run.history.Seed(restore.history)
	}
	runCtx, runSpan := otelmetrics.StartRunSpan(runCtx, c.tracerProvider, run.id, defaults.workflowType)
	run.span = runSpan
	cleanup := func(cause error) error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		closeErr := run.Close(cleanupCtx)
		if closeErr == nil {
			return cause
		}
		return errors.Join(cause, closeErr)
	}
	// Every provider is just a model: no runtime is started eagerly. The host asks
	// the runtime manager which backend serves a model and starts one runtime per
	// runtime key on demand, so api, antigravity and acp are all just models.
	cfg, cfgErr := c.modelConfigOrFile()
	if cfgErr != nil {
		return nil, cleanup(cfgErr)
	}
	reg := c.liveRegistry(cfg)
	// Runtimes start lazily, sometimes before the run that owns them exists:
	// workflow.New may open the first session while StartRun is still building
	// the run. Every started runtime is therefore buffered until the run exists
	// and attached then, so the run subscribes to its events and answers its
	// permission requests no matter when the backend was spawned.
	var startedMu sync.Mutex
	var started []*agent.Runtime
	var target *Run
	rm := &runtimeManager{
		core:    c,
		reg:     reg,
		runID:   run.id,
		cwd:     cwd,
		addDirs: ownDirs,
	}
	rm.setCallback(func(rt *agent.Runtime) {
		startedMu.Lock()
		r := target
		if r == nil {
			started = append(started, rt)
			startedMu.Unlock()
			return
		}
		startedMu.Unlock()
		if err := r.attachRuntime(runCtx, rt); err != nil {
			c.opts.logger.Warn("core: attach runtime", "run", r.id, logErrorKey, err)
		}
	})
	hostOpts := Options{
		AgentDir:       c.opts.agentDir,
		Cwd:            cwd,
		AddDirs:        ownDirs,
		AddDirsNow:     c.settingDirs,
		Model:          run.model,
		Pin:            task.Pin,
		Effort:         run.effort,
		QueueModes:     c.queueModes,
		EffortNow:      c.defaultEffort,
		BridgeCommand:  c.opts.bridge,
		Logger:         c.opts.logger,
		Events:         run.workflowEvent,
		Policies:       c.policies(),
		Runner:         c.runner(),
		Env:            c.env(),
		Doer:           c.opts.doer,
		Resume:         fromResume(task.Resume),
		Models:         c.mergeExtraProviders(cfg),
		Runtimes:       rm,
		Registry:       reg,
		WorkflowType:   defaults.workflowType,
		TypeChosen:     task.WorkflowType != "",
		HasUI:          task.Interactive,
		AwayRisk:       c.awayRisk,
		Setting:        c.setting,
		NoInstalls:     c.opts.noInstalls,
		ToModel:        c.opts.toModel,
		Metrics:        c.metrics,
		TracerProvider: c.tracerProvider,
		Pricing:        c.opts.pricing,
		Replay:         run.history.Replay,
	}
	if restore != nil {
		hostOpts.Resume.transcript = restore.transcript
	}
	hostOpts.GitHub = c.opts.gitHub
	hostOpts.Accounts = c.Accounts()
	if c.opts.previews != nil {
		hostOpts.Previews = c.opts.previews.For(run.id, append([]string{cwd}, addDirs...))
	}
	if c.opts.settings != nil {
		client := toolloop.NewWebClient()
		client.Env = settings.EnvFunc(c.opts.settings, c.settingEnv())
		hostOpts.ModelConfig = c.liveModelConfig
		hostOpts.Secrets = c.opts.settings
		hostOpts.Skills = c.opts.settings
		hostOpts.SkillSources = c.opts.skillSources
		hostOpts.Web = client
		embedder, err := c.opts.settings.Embedder(nil)
		if err != nil {
			c.opts.logger.Warn("core: memory embedder", "run", run.id, logErrorKey, err)
		}
		hostOpts.Embedder = embedder
	}
	hostOpts.Runnable = reg.Runnable(runCtx)
	if c.opts.starter == nil && strings.TrimSpace(task.Model) == "" {
		lead := spec.Home
		if wt, err := lookupType(types, defaults.workflowType); err == nil && task.WorkflowType != "" && wt.Lead != "" {
			lead = wt.Lead
		}
		if err := preflightLead(runCtx, c.mergeExtraProviders(cfg), lead, task.Pin, hostOpts.Runnable); err != nil {
			return nil, cleanup(err)
		}
	}
	host, err := NewHost(runCtx, nil, hostOpts)
	if err != nil {
		return nil, cleanup(err)
	}
	run.host = host
	rm.setScope(host.liveScope)
	run.waits = toolbridge.NewWaitFold(host.jobs.WasIssued, host.isWait)
	shown := func(job, sessionID string, failed bool, text string) {
		if event, ok := run.waits.Finish(job, sessionID, failed, text); ok {
			run.publishEvent(event.Type, event.SessionID, time.Now(), event.Data)
		}
	}
	host.jobShown.Store(&shown)
	// The run now exists: from here on runtimes attach as they start, and the
	// ones already started while workflow.New was opening its first session are
	// attached now.
	startedMu.Lock()
	target = run
	pending := started
	started = nil
	startedMu.Unlock()
	for _, rt := range pending {
		if err := run.attachRuntime(runCtx, rt); err != nil && !errors.Is(err, ErrClosed) {
			return nil, cleanup(err)
		}
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, cleanup(ErrClosed)
	}
	c.runs[run.id] = run
	c.order = append(c.order, run.id)
	if c.opts.runStore {
		c.starting.Add(1)
	}
	host.setAccounts(c.accounts)
	c.mu.Unlock()
	if c.opts.runStore {
		func() {
			defer c.starting.Done()
			if err := run.keep(); err != nil {
				c.opts.logger.Warn("core: keep a run", "run", run.id, logErrorKey, err)
			}
		}()
	}
	c.notices.Publish(RunNotice{Type: RunStarted, RunID: run.id})
	switch {
	case task.Away == "":
	case task.Resume != nil:
		host.restoreAway(task.Away)
	default:
		host.requestAway(task.Away)
	}
	if task.Resume != nil {
		if err := host.Resume(); err != nil {
			return nil, cleanup(err)
		}
		if text != "" {
			if err := host.Input(ctx, text, ""); err != nil {
				return nil, cleanup(err)
			}
		}
		return run, nil
	}
	if err := host.StartWith(task.Text, Attached{Images: task.Images, Files: task.Files}); err != nil {
		return nil, cleanup(err)
	}
	return run, nil
}

func (c *Core) newRun(ctx context.Context, cwd string, addDirs []string, defaults runDefaults) (*Run, error) {
	id, err := base.RandomHex(8)
	if err != nil {
		return nil, err
	}
	run := &Run{
		id:     id,
		core:   c,
		bus:    pubsub.New[Event](pubsub.DefaultBuffer),
		model:  defaults.model,
		effort: defaults.effort,
	}
	run.sub = run.bus.Subscribe()
	// A runtime per model starts lazily instead of one eager primary runtime, so
	// the run begins without a subprocess or profile.
	return run, nil
}

func (c *Core) housekeeping() housekeeping.Config {
	cfg := housekeeping.Config{AgentDir: c.opts.agentDir, Logger: c.opts.logger, Env: c.env, Runner: c.runner, KeptRuns: c.tidyKeptRuns, Runs: c.rotatableRuns, Temp: c.opts.tidyTemp, Metrics: func() housekeeping.Metrics {
		if !c.metricsOpened {
			return nil
		}
		return c.metricsStore
	}}
	if c.opts.settings != nil {
		cfg.Setting, cfg.Duration = c.setting, c.settingDuration
	}
	return cfg
}

func (c *Core) runner() adapter.Runner {
	if c.opts.runner != nil {
		return c.opts.runner
	}
	var base adapter.Runner
	if env := c.env(); env != nil {
		base = ExecRunner(env)
	}
	// A configured agy path that is not on PATH still has to reach every place
	// that spawns agy, so the runner rewrites the bare command name instead of
	// mutating the process PATH.
	if agyPath := strings.TrimSpace(c.opts.agyPath); agyPath != "" {
		if base == nil {
			base = execrun.Runner{}
		}
		return agyPathRunner{base: base, agyPath: agyPath}
	}
	return base
}

// agyPathRunner points every `agy` invocation at the configured binary path and
// forwards every other command unchanged to base.
type agyPathRunner struct {
	base    adapter.Runner
	agyPath string
}

func (r agyPathRunner) Run(ctx context.Context, name string, args []string, opts adapter.RunOpts, onLine func(string)) (adapter.Result, error) {
	if name == "agy" {
		name = r.agyPath
	}
	return r.base.Run(ctx, name, args, opts, onLine)
}

// AgyCatalog returns the agy model catalog of this Core. The catalog caches the
// `agy models` result, so it is built once and reused: building a fresh catalog on
// every call would spawn a fresh `agy models` subprocess on every call.
func (c *Core) AgyCatalog() *spec.AgyCatalog {
	c.agyCatalogOnce.Do(func() {
		runner := c.runner()
		if runner == nil {
			runner = execrun.Runner{}
		}
		c.agyCatalog = coding.NewAgyCatalog(runner)
	})
	return c.agyCatalog
}

func (c *Core) subprocessEnv(base []string) []string {
	env := base
	if c.opts.envSet {
		env = slices.Clone(c.opts.env)
		env = append(env, base...)
		if env == nil {
			env = []string{}
		}
	}
	if c.opts.homeSet {
		env = withHomeEnv(env, c.opts.home)
	}
	return env
}

func (c *Core) env() []string {
	if !c.opts.envSet && !c.opts.homeSet {
		return nil
	}
	return c.subprocessEnv(nil)
}

func (c *Core) homeEnv() []string {
	if !c.opts.homeSet {
		return nil
	}
	return withHomeEnv(c.baseEnv(), c.opts.home)
}

func (c *Core) baseEnv() []string {
	if c.opts.envSet {
		return slices.Clone(c.opts.env)
	}
	return os.Environ()
}

func (c *Core) settingEnv() func(string) string {
	if !c.opts.envSet {
		return nil
	}
	return func(string) string { return "" }
}

func withHomeEnv(base []string, home string) []string {
	pairs := [][2]string{
		{"HOME", home},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config")},
		{"XDG_DATA_HOME", filepath.Join(home, ".local", "share")},
		{"XDG_CACHE_HOME", filepath.Join(home, ".cache")},
		{"XDG_STATE_HOME", filepath.Join(home, ".local", "state")},
	}
	done := make(map[string]bool, len(pairs))
	out := make([]string, 0, len(base)+len(pairs))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		matched := false
		for _, pair := range pairs {
			if pair[0] != key {
				continue
			}
			matched = true
			if !done[pair[0]] {
				out = append(out, pair[0]+"="+pair[1])
				done[pair[0]] = true
			}
			break
		}
		if !matched {
			out = append(out, entry)
		}
	}
	for _, pair := range pairs {
		if !done[pair[0]] {
			out = append(out, pair[0]+"="+pair[1])
		}
	}
	return out
}

func (c *Core) policies() []agent.PermissionPolicy {
	var out []agent.PermissionPolicy
	for _, ext := range c.opts.extensions {
		holder, ok := ext.(PolicyExtension)
		if !ok {
			continue
		}
		if policy := holder.PermissionPolicy(); policy != nil {
			out = append(out, policy)
		}
	}
	if c.opts.policy != nil {
		out = append(out, c.opts.policy)
	}
	return out
}

func (c *Core) Run(id string) (*Run, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.runs[id]
	if run == nil {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	return run, nil
}

// Busy says whether some run is working: a turn is going on or queued. A
// restart in place waits until none is.
func (c *Core) Busy() bool {
	for _, run := range c.Runs() {
		if run.host != nil && (!run.host.IsIdle() || run.host.queue.Busy() || run.host.awaitingJobs()) {
			return true
		}
	}
	return false
}

func (c *Core) Runs() []*Run {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Run, 0, len(c.order))
	for _, id := range c.order {
		if run := c.runs[id]; run != nil {
			out = append(out, run)
		}
	}
	return out
}

// Registry returns the provider registry built from cfg for this Core. Callers
// that hold a loaded configuration can ask it for models, runnability and
// workers without knowing which transport serves a model.
func (c *Core) Registry(cfg spec.ModelConfig) *agent.BackendRegistry {
	return c.registry(cfg)
}

// modelConfigOrFile loads the model configuration of this Core: the settings
// store when one is configured, the workflow-models.json file in the agent dir
// otherwise. It lets unified registry mode work with or without a settings store.
func (c *Core) modelConfigOrFile() (spec.ModelConfig, error) {
	if c.opts.settings != nil {
		return c.modelConfig()
	}
	return spec.LoadModelConfig(c.opts.agentDir, nil)
}

func (c *Core) Home() string {
	if !c.opts.homeSet {
		return ""
	}
	return c.opts.home
}

// Models lists the models this Core may use. Every api, antigravity and acp model
// is answered by the registry, so the caller never sees a transport distinction.
func (c *Core) Models(ctx context.Context) ([]Model, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		return nil, err
	}
	models, err := c.registry(cfg).Models(ctx)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 && c.opts.starter != nil {
		// An injected starter is an in-process fake agent: the registry has no
		// catalog to ask. A run that already started a runtime through that
		// starter advertises its models on the live session, so ask the active
		// runs first: probing would spawn a second runtime on the shared fake.
		if active := c.activeModels(ctx); len(active) > 0 {
			return active, nil
		}
		return c.probeModels(ctx)
	}
	out := make([]Model, 0, len(models))
	for _, model := range models {
		out = append(out, Model{ID: model.Key(), Name: model.Name, Efforts: model.Efforts})
	}
	return out, nil
}

// activeModels lists the models advertised by the runs that are already
// alive, in run order. It lets a fake-starter Core answer from the runtime that
// its runs started instead of spawning a fresh probe runtime.
func (c *Core) activeModels(ctx context.Context) []Model {
	c.mu.Lock()
	runs := make([]*Run, 0, len(c.order))
	for _, id := range c.order {
		if run := c.runs[id]; run != nil && run.host != nil {
			runs = append(runs, run)
		}
	}
	c.mu.Unlock()
	for _, run := range runs {
		models, err := run.host.AvailableModels(ctx)
		if err != nil || len(models) == 0 {
			continue
		}
		out := make([]Model, 0, len(models))
		for _, model := range models {
			out = append(out, Model{ID: model.ID, Name: model.Name})
		}
		return out
	}
	return nil
}

func (c *Core) probeModels(ctx context.Context) (models []Model, err error) {
	dir, err := os.MkdirTemp("", "endmin-cli-models-")
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, func() error {
		return os.RemoveAll(dir)
	})
	rt, cleanup, err := c.probeRuntime(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	defer base.JoinErr(&err, func() error {
		return rt.Close(closeCtx)
	})
	session, err := rt.NewSession(ctx, agent.SessionOptions{Cwd: dir})
	if err != nil {
		return nil, err
	}
	return sessionModels(session), nil
}

func sessionModels(session *agent.Session) []Model {
	models := session.Models()
	if models == nil {
		return nil
	}
	out := make([]Model, 0, len(models.AvailableModels))
	for _, model := range models.AvailableModels {
		out = append(out, Model{ID: model.ModelID, Name: model.Name, Description: model.Description})
	}
	return out
}

func (c *Core) setting(key string) string {
	if c.opts.settings == nil {
		return ""
	}
	return c.settingString(key)
}

func (c *Core) awayRisk() string {
	if c.opts.settings == nil {
		return ""
	}
	return c.settingString("afk.risk")
}

func (c *Core) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.tidier.Stop()
	if c.stopFollow != nil {
		c.stopFollow()
	}
	runs := make([]*Run, 0, len(c.runs))
	for _, run := range c.runs {
		runs = append(runs, run)
	}
	c.runs = make(map[string]*Run)
	c.order = nil
	c.mu.Unlock()
	var err error
	for _, run := range runs {
		err = errors.Join(err, run.Close(ctx))
	}
	c.starting.Wait()
	c.notices.Close()
	c.tidier.Wait()
	if c.shutdownTracer != nil {
		err = errors.Join(err, c.shutdownTracer(ctx))
	}
	if c.metricsOpened {
		err = errors.Join(err, c.metricsStore.Close())
		c.metricsOpened = false
	}
	return err
}

func (c *Core) remove(id string) {
	c.mu.Lock()
	_, known := c.runs[id]
	delete(c.runs, id)
	for i, existing := range c.order {
		if existing == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.mu.Unlock()
	if known {
		c.notices.Publish(RunNotice{Type: RunClosed, RunID: id})
	}
}

func (r *Run) ID() string {
	return r.id
}

func (r *Run) Events() <-chan Event {
	return r.sub.Events()
}

func (r *Run) Subscribe() *pubsub.Subscription[Event] {
	return r.bus.Subscribe()
}

func (r *Run) Steer(ctx context.Context, text string) error {
	return r.host.Input(ctx, text, DeliverAsSteer)
}

func (r *Run) FollowUp(ctx context.Context, text string) error {
	return r.host.Input(ctx, text, DeliverAsFollowUp)
}

// SteerWith steers with what is attached to the text.
func (r *Run) SteerWith(ctx context.Context, text string, with Attached) error {
	return r.host.InputWith(ctx, text, with, DeliverAsSteer)
}

// FollowUpWith follows up with what is attached to the text.
func (r *Run) FollowUpWith(ctx context.Context, text string, with Attached) error {
	return r.host.InputWith(ctx, text, with, DeliverAsFollowUp)
}

func (r *Run) Abort(ctx context.Context) error {
	return r.host.Abort(ctx)
}

func (r *Run) Queue() Queue {
	return r.host.Queue()
}

func (r *Run) ClearQueue(ctx context.Context) (Queue, error) {
	if ctx == nil {
		return Queue{}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return Queue{}, err
	}
	return r.host.ClearQueue(), nil
}

func (r *Run) SetSteeringMode(ctx context.Context, mode string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.host.SetSteeringMode(mode)
}

func (r *Run) SetFollowUpMode(ctx context.Context, mode string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.host.SetFollowUpMode(mode)
}

func (r *Run) RespondPermission(requestID, optionID string) error {
	candidates := r.permissionRuntimes()
	if len(candidates) == 0 {
		return ErrClosed
	}
	var err error
	for _, rt := range candidates {
		// A permission request belongs to exactly one runtime, so an ErrNotFound
		// just means this one was not the asker: keep looking.
		err = rt.RespondPermission(requestID, optionID)
		if err == nil || !errors.Is(err, agent.ErrNotFound) {
			return err
		}
	}
	return err
}

// permissionRuntimes lists every runtime that may have asked for a permission,
// most recently used first. A run may hold one runtime per backend, so the
// answer must reach whichever of them is currently prompting, not only the one
// the host reports as active.
func (r *Run) permissionRuntimes() []*agent.Runtime {
	r.mu.Lock()
	attached := slices.Clone(r.runtimes)
	r.mu.Unlock()
	out := make([]*agent.Runtime, 0, len(attached)+2)
	seen := make(map[*agent.Runtime]bool, len(attached)+2)
	add := func(rt *agent.Runtime) {
		if rt == nil || seen[rt] {
			return
		}
		seen[rt] = true
		out = append(out, rt)
	}
	if r.host != nil {
		add(r.host.ActiveRuntime())
	}
	for _, rt := range attached {
		add(rt)
	}
	return out
}

func (r *Run) RespondUI(id, value string, ok bool) error {
	return r.host.RespondUI(id, value, ok)
}

func (r *Run) SetModel(ctx context.Context, model string) error {
	if err := validateOption(ctx, "model", model); err != nil {
		return err
	}
	if !r.host.PinModel(model) {
		return fmt.Errorf("%w: model %s", ErrInvalidOption, model)
	}
	r.history.MarkMetaDirty()
	return nil
}

func (r *Run) Unpin(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.host.UnpinModel()
	r.history.MarkMetaDirty()
	return nil
}

func (r *Run) SetEffort(ctx context.Context, effort string) error {
	if err := validateOption(ctx, "effort", effort); err != nil {
		return err
	}
	r.host.SetEffortLevel(effort)
	return nil
}

func validateOption(ctx context.Context, name, value string) error {
	if ctx == nil {
		return ErrNilContext
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: empty %s", ErrInvalidOption, name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (r *Run) State() State {
	workflowState := r.host.State()
	activity := r.Activity()
	r.mu.Lock()
	closed, failed := r.closed, r.failed
	r.mu.Unlock()
	status := StatusRunning
	switch {
	case closed:
		status = StatusClosed
	case failed:
		status = StatusFailed
	case !activity.Busy:
		status = StatusIdle
	}
	return State{RunID: r.id, Status: status, Workflow: workflowState, Activity: activity, Info: r.info}
}

func (r *Run) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	runtimes := slices.Clone(r.runtimes)
	subs := slices.Clone(r.runtimeSub)
	r.mu.Unlock()
	// Where the run stands is kept before its session closes. A run closed
	// because the process ends goes on in the next one.
	r.core.mu.Lock()
	ending := r.core.closed
	r.core.mu.Unlock()
	keepErr := r.unkeep(ending)
	if r.stop != nil {
		r.stop()
	}
	for _, sub := range subs {
		if sub != nil {
			sub.Unsubscribe()
		}
	}
	var err error
	if r.host != nil && !ending {
		r.host.EndLeases(ctx)
	}
	if r.host != nil {
		// The host owns the runtimes it started through the runtime manager and
		// closes them, and their profiles, when it closes.
		err = errors.Join(err, r.host.Close(ctx))
	}
	for _, rt := range runtimes {
		err = errors.Join(err, rt.Close(ctx))
	}
	if r.span != nil {
		r.span.End()
	}
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
	}
	r.bus.Close()
	r.core.remove(r.id)
	return errors.Join(keepErr, err)
}

func (r *Run) workflowEvent(event HostEvent) {
	r.publishEvent(event.Type, event.SessionID, event.Time, event.Data)
}

// attachRuntime subscribes a runtime the host started to the run event bus. A
// run holds one runtime per backend, so every started runtime is forwarded, and
// a runtime that arrives after the run closed is closed immediately.
func (r *Run) attachRuntime(ctx context.Context, rt *agent.Runtime) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		return errors.Join(ErrClosed, rt.Close(closeCtx))
	}
	sub := rt.SubscribeStream()
	r.runtimeSub = append(r.runtimeSub, sub)
	r.runtimes = append(r.runtimes, rt)
	r.mu.Unlock()
	r.wg.Go(func() {
		r.forwardFrom(ctx, sub)
	})
	return nil
}

func (r *Run) forwardFrom(ctx context.Context, sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			r.runtimeSigns.Sign()
			if event, ok = r.waits.Fold(event); !ok {
				continue
			}
			if event.Type == agent.EventSessionUpdate {
				r.publishAccountUpdate(event)
			}
			r.publishEvent(event.Type, event.SessionID, event.Time, event.Data)
		case <-ctx.Done():
			return
		}
	}
}

func (r *Run) publishAccountUpdate(event agent.Event) {
	data, ok := event.Data.(agent.SessionUpdateData)
	if !ok || data.Kind != acp.UpdateAccount {
		return
	}
	var update acp.AccountUpdate
	if err := json.Unmarshal(data.Update, &update); err != nil {
		return
	}
	r.publishEvent(EventAccountUpdate, event.SessionID, event.Time, AccountUpdate{Provider: update.Provider, Account: update.Account, From: update.From, Reason: update.Reason})
}

func (r *Run) publishEvent(kind agent.EventType, sessionID string, at time.Time, data any) {
	r.publish(Event{Type: string(kind), SessionID: sessionID, Time: at, Data: data})
}

func (r *Run) publish(event Event) {
	if event.Time.IsZero() {
		event.Time = time.Now()
	}
	event.RunID = r.id
	if event.Type == string(agent.EventError) {
		if _, ok := event.Data.(agent.ErrorData); ok {
			r.markFailed()
		}
	}
	for _, ext := range r.core.opts.extensions {
		ext.OnEvent(event)
	}
	r.history.Publish(event, r.bus, r.core.opts.runStore)
}

func (r *Run) markFailed() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func (h *Host) AgentDir() string {
	return h.opts.AgentDir
}

func (h *Host) Now() time.Time {
	return h.now()
}

func (h *Host) NewID() string {
	id, err := base.RandomHex(8)
	if err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return id
}

var (
	ErrNotFound         = errors.New("core: not found")
	ErrClosed           = errors.New("core: closed")
	ErrNilContext       = errors.New("core: nil context")
	ErrInvalidOption    = errors.New("core: invalid option")
	ErrInvalidExtension = errors.New("core: invalid extension")
	// ErrNoPrimaryModel reports that no model could be resolved for a request.
	// Every provider is just a model now, so the name is kept for compatibility.
	ErrNoPrimaryModel = errors.New("core: no model is available")
)

// ErrLeadModel reports that the pool leading a run's first session has no
// runnable model, so
// the run cannot start at all.
type ErrLeadModel struct {
	Role     spec.Role
	Attempts []failover.Attempt
}

func (e *ErrLeadModel) Error() string {
	if e == nil {
		return ""
	}
	label := "Home"
	if e.Role != "" {
		label = e.Role.Spec().Label
	}
	msg := label + " model: no runnable model"
	if len(e.Attempts) > 0 {
		msg += " — " + failover.FmtAttempts(e.Attempts)
	}
	return msg
}

type Event = runs.Event

func WithRunStore() Option {
	return func(o *options) { o.runStore = true }
}

var errNoRunStore = fmt.Errorf("%w: runs are not kept; see WithRunStore", ErrNotFound)

func (c *Core) WatchRuns() *pubsub.Subscription[RunNotice] {
	return c.notices.Subscribe()
}

func (r *Run) Info() RunInfo {
	return r.info
}

func (r *Run) Attach() ([]Event, *pubsub.Subscription[Event]) {
	return r.history.Attach(r.bus)
}

func (r *Run) keep() error {
	r.keepMu.Lock()
	defer r.keepMu.Unlock()
	log, err := runs.OpenLog(r.core.opts.agentDir, r.id, r.core.opts.logger)
	if err != nil {
		return err
	}
	log.SetMeta(r.meta)
	r.mu.Lock()
	closed := r.closed
	r.history.StartLog(log)
	if !closed {
		r.wg.Go(func() { r.flushing(log) })
	}
	r.mu.Unlock()
	if closed {
		// The process ended while the run began: the next one goes on with it.
		r.logClosed = true
		return errors.Join(ErrClosed, log.Close(&r.history, true))
	}
	return nil
}

func (r *Run) flushing(log *runs.RunLog) {
	ticker := time.NewTicker(runs.FlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := r.flush(log, true); err != nil {
				r.core.opts.logger.Warn("core: keep a run", "run", r.id, logErrorKey, err)
			}
		case <-log.Stopped():
			return
		}
	}
}

func (r *Run) flush(log *runs.RunLog, live bool) error {
	return log.Flush(&r.history, live)
}

func (r *Run) meta() runs.Meta {
	meta := runs.Meta{ID: r.id, Info: r.info, Title: r.Title()}
	if r.host != nil {
		state := r.host.State()
		meta.Model, meta.Effort = state.Model, state.Effort
		meta.Pin = r.host.sess.pinModel()
		meta.Checkpoint = r.Checkpoint()
		meta.Busy = r.Busy()
		meta.Jobs = r.host.backgroundJobs()
		if r.host.Away() {
			meta.Away = r.host.away.Limit().String()
		}
	}
	return meta
}

func (r *Run) unkeep(live bool) error {
	r.keepMu.Lock()
	defer r.keepMu.Unlock()
	log := r.history.CurrentLog()
	if r.logClosed || log == nil {
		return nil
	}
	r.logClosed = true
	// The last save writes where the run stands even when no event came since
	// the one before: a job may have finished in between.
	r.history.MarkMetaDirty()
	return log.Close(&r.history, live)
}

func (r *Run) Title() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.title
}

func (r *Run) SetTitle(title string) {
	title = strings.TrimSpace(title)
	r.mu.Lock()
	changed := r.title != title
	r.title = title
	r.mu.Unlock()
	if changed {
		r.history.MarkMetaDirty()
	}
}

func (r *Run) LastActive() time.Time {
	return r.history.LastActive(r.info.Started)
}

func validRunID(id string) error {
	if err := runs.ValidID(id); err != nil {
		return fmt.Errorf("%w: run %q", ErrNotFound, id)
	}
	return nil
}

func (c *Core) StoredRuns() ([]StoredRun, error) {
	if !c.opts.runStore {
		return nil, nil
	}
	return runs.StoredRuns(c.opts.agentDir)
}

func (c *Core) Restore(ctx context.Context, id string) (*Run, error) {
	if !c.opts.runStore {
		return nil, errNoRunStore
	}
	c.restoreMu.Lock()
	defer c.restoreMu.Unlock()
	if run, err := c.Run(id); err == nil {
		return run, nil
	}
	if err := validRunID(id); err != nil {
		return nil, err
	}
	meta, err := runs.ReadMeta(c.opts.agentDir, id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	history, said, err := readForRestore(c.opts.agentDir, id, meta.Info.Text)
	if err != nil {
		return nil, err
	}
	cp := meta.Checkpoint
	task := Task{
		Cwd:          meta.Info.Cwd,
		AddDirs:      meta.Info.AddDirs,
		Model:        meta.Model,
		Pin:          meta.Pin,
		Effort:       meta.Effort,
		WorkflowType: cp.WorkflowType,
		Interactive:  true,
		Away:         meta.Away,
		Resume: &Resume{
			SessionID:    cp.SessionID,
			Entries:      cp.Entries,
			Interrupted:  meta.Busy || len(meta.Jobs) > 0,
			Jobs:         meta.Jobs,
			WorkflowType: cp.WorkflowType,
		},
	}
	return c.startRun(ctx, task, &restoring{meta: meta, history: history, transcript: said})
}

func (c *Core) RestoreLive(ctx context.Context) ([]*Run, error) {
	stored, err := c.StoredRuns()
	if err != nil {
		return nil, err
	}
	var runs []*Run
	var errs error
	for _, kept := range stored {
		if !kept.Live {
			continue
		}
		run, err := c.Restore(ctx, kept.ID)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("run %s: %w", kept.ID, err))
			continue
		}
		runs = append(runs, run)
	}
	return runs, errs
}

func (c *Core) ForgetRun(id string) error {
	if _, err := c.Run(id); err == nil {
		return fmt.Errorf("run %s is going on; close it first", id)
	}
	if err := validRunID(id); err != nil {
		return err
	}
	return runs.ForgetRun(c.opts.agentDir, id)
}

type restoring struct {
	meta       runs.Meta
	history    runs.HistoryRead
	transcript []transcript.Item
}

func (c *Core) tidyKeptRuns(now time.Time, keep time.Duration) (int, error) {
	if !c.opts.runStore {
		return 0, nil
	}
	return runs.TidyKeptRuns(c.opts.agentDir, now, keep, func(id string) bool {
		_, err := c.Run(id)
		return err == nil
	})
}

func (c *Core) rotatableRuns() ([]storage.Kept, error) {
	if !c.opts.runStore {
		return nil, nil
	}
	return runs.Rotatable(c.opts.agentDir, func(id string) bool {
		_, err := c.Run(id)
		return err == nil
	})
}

type Extension interface {
	Name() string
	OnEvent(Event)
}

type PolicyExtension interface {
	PermissionPolicy() agent.PermissionPolicy
}

type options struct {
	tidyTemp           func(time.Time) error
	toModel            []modelio.Middleware
	agyPath            string
	agentDir           string
	home               string
	bridge             BridgeCommand
	policy             agent.PermissionPolicy
	logger             *slog.Logger
	extensions         []Extension
	runStore           bool
	previews           Previews
	gitHub             adapter.GitHub
	permissionTimeout  time.Duration
	cancelGrace        time.Duration
	model              string
	effort             string
	addDirs            []string
	settings           *settings.Store
	skillSources       *skillsource.Keeper
	fileSystem         bool
	withoutScratch     bool
	withoutAntigravity bool
	withoutACP         bool
	extraProviders     map[string]spec.Provider
	homeSet            bool
	env                []string
	envSet             bool
	starter            acp.Starter
	runner             adapter.Runner
	noInstalls         bool
	doer               llm.Doer
	metrics            *metrics.Collector
	tracerProvider     trace.TracerProvider
	pricing            spec.ModelInfoer
}

type Option func(*options)

func WithAgyPath(path string) Option {
	return func(o *options) { o.agyPath = path }
}

func WithAgentDir(dir string) Option {
	return func(o *options) { o.agentDir = dir }
}

func WithHome(home string) Option {
	return func(o *options) {
		if strings.TrimSpace(home) == "" {
			return
		}
		o.home = home
		o.homeSet = true
	}
}

func WithEnv(env []string) Option {
	return func(o *options) {
		o.env = slices.Clone(env)
		if o.env == nil {
			o.env = []string{}
		}
		o.envSet = true
	}
}

func WithBridgeCommand(command BridgeCommand) Option {
	return func(o *options) { o.bridge = command }
}

func WithPolicy(policy agent.PermissionPolicy) Option {
	return func(o *options) { o.policy = policy }
}

func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

func WithExtension(ext Extension) Option {
	return func(o *options) {
		if ext != nil {
			o.extensions = append(o.extensions, ext)
		}
	}
}

func WithPermissionTimeout(timeout time.Duration) Option {
	return func(o *options) {
		if timeout > 0 {
			o.permissionTimeout = timeout
		}
	}
}

func WithCancelGrace(grace time.Duration) Option {
	return func(o *options) {
		if grace > 0 {
			o.cancelGrace = grace
		}
	}
}

func WithModel(model string) Option {
	return func(o *options) { o.model = model }
}

func WithSettings(store *settings.Store) Option {
	return func(o *options) {
		if store != nil {
			o.settings = store
		}
	}
}

func WithFileSystem(enabled bool) Option {
	return func(o *options) { o.fileSystem = enabled }
}

// WithoutInstalls never offers to install a program that is missing, as its
// users may not change the machine.
func WithoutInstalls() Option {
	return func(o *options) { o.noInstalls = true }
}

func WithoutScratch() Option {
	return func(o *options) { o.withoutScratch = true }
}

func WithoutAntigravity() Option {
	return func(o *options) { o.withoutAntigravity = true }
}

// WithoutACP hides and refuses every acp provider, including the ones registered
// from the command line, so a Core never spawns an arbitrary agent subprocess.
func WithoutACP() Option {
	return func(o *options) { o.withoutACP = true }
}

// WithProvider registers one more provider for this Core only, which is how the
// CLI turns --acp-command and --acp-arg into an ACP provider without writing the
// agent into the persisted model configuration. Providers named here win over the
// ones loaded from settings.
func WithProvider(name string, p spec.Provider) Option {
	return func(o *options) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if o.extraProviders == nil {
			o.extraProviders = make(map[string]spec.Provider, 1)
		}
		o.extraProviders[name] = p
	}
}

func WithStarter(starter acp.Starter) Option {
	return func(o *options) { o.starter = starter }
}

// WithTidyTemp is called every day to clear the process's temporary directory.
func WithTidyTemp(tidy func(now time.Time) error) Option {
	return func(o *options) { o.tidyTemp = tidy }
}

func WithRunner(runner adapter.Runner) Option {
	return func(o *options) { o.runner = runner }
}

// WithModelInput adds middleware for everything the models of every run read.
// It sees text after secrets were taken out.
func WithModelInput(stages ...modelio.Middleware) Option {
	return func(o *options) {
		o.toModel = append(o.toModel, stages...)
	}
}

func WithDoer(doer llm.Doer) Option {
	return func(o *options) { o.doer = doer }
}

// WithMetrics shares one collector across every run of the Core.
func WithMetrics(collector *metrics.Collector) Option {
	return func(o *options) {
		if collector != nil {
			o.metrics = collector
		}
	}
}

// WithPricing sets the model price lookup the default metrics collector uses
// to estimate USD cost.
func WithPricing(pricing spec.ModelInfoer) Option {
	return func(o *options) { o.pricing = pricing }
}

func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(o *options) { o.tracerProvider = tp }
}

const (
	TypeCoding  = coding.Name
	TypeHome    = home.Name
	DefaultType = TypeHome
)

var ErrUnknownType = errors.New("workflow: unknown workflow type")

func buildTypes(extra ...adapter.Type) []adapter.Type {
	workflows := append([]adapter.Type{coding.Type(), ops.Type()}, extra...)
	calls := func(t adapter.Type) []adapter.Lending { return []adapter.Lending{call.Lending(workflows, t.Name)} }
	return routing.Crossed(append([]adapter.Type{home.Type(workflows)}, workflows...), calls, slices.Concat([]adapter.Lending{rfc.Lending(), history.Lending(), preview.Lending(), github.Lending()}, leasetools.Lendings())...)
}

// builtinTypes lists every workflow type the host can run. A new workflow
// type is a package under internal/workflow that returns an adapter.Type;
// adding it here makes it selectable with the default.workflow setting or a
// task's workflowType.
var builtinTypes = discoverBuiltins()

func discoverBuiltins() []adapter.Type {
	return catalog.Types("", func(declared, drivers []adapter.Type) []adapter.Type {
		return buildTypes(extraTypes(declared, drivers)...)
	}).Types
}

func extraTypes(discovered, drivers []adapter.Type) []adapter.Type {
	seen := map[string]bool{
		TypeHome:   true,
		TypeCoding: true,
		ops.Name:   true,
	}
	var extra []adapter.Type
	for _, typ := range slices.Concat(discovered, drivers) {
		if seen[typ.Name] {
			continue
		}
		seen[typ.Name] = true
		extra = append(extra, typ)
	}
	return extra
}

func NormalizeType(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return DefaultType
	}
	return name
}

func typesFor(cwd string) ([]adapter.Type, []error) {
	if cwd == "" {
		return builtinTypes, nil
	}
	res := catalog.Types(cwd, func(declared, drivers []adapter.Type) []adapter.Type {
		return buildTypes(extraTypes(declared, drivers)...)
	})
	if !res.Project {
		return builtinTypes, res.Errors
	}
	return res.Types, res.Errors
}

func lookupType(types []adapter.Type, name string) (adapter.Type, error) {
	normalized := NormalizeType(name)
	for _, t := range types {
		if t.Name == normalized {
			return t, nil
		}
	}
	return adapter.Type{}, fmt.Errorf("%w: %q", ErrUnknownType, name)
}

func LookupType(name string) (adapter.Type, error) {
	return lookupType(builtinTypes, name)
}

func Types() []adapter.Type {
	return slices.Clone(builtinTypes)
}

// Workflows are the types home hands work to: every type but home.
func Workflows() []adapter.Type {
	return workflowsOf(Types())
}

func LookupTypeIn(cwd, name string) (adapter.Type, error) {
	types, _ := typesFor(cwd)
	return lookupType(types, name)
}

func WorkflowsIn(cwd string) []adapter.Type {
	types, _ := typesFor(cwd)
	return workflowsOf(slices.Clone(types))
}

func workflowsOf(types []adapter.Type) []adapter.Type {
	return slices.DeleteFunc(types, func(t adapter.Type) bool { return t.Name == TypeHome })
}

func (h *Host) LookupType(name string) (adapter.Type, error) {
	return LookupTypeIn(h.opts.Cwd, name)
}

func (h *Host) Types() []adapter.Type {
	types, _ := typesFor(h.opts.Cwd)
	return slices.Clone(types)
}

func (h *Host) Workflows() []adapter.Type {
	return workflowsOf(h.Types())
}

const (
	ModeDefault     = "default"
	ModePlan        = "plan"
	ModeAcceptEdits = "accept-edits"
)

func stageOf(entries []spec.Entry) (int, bool) {
	marker, ok := endminworkflow.StageMarker(entrySet(entries))
	if !ok {
		return 0, false
	}
	return marker.Stage, true
}

func stageLabel(stage int, live bool) string {
	if !live {
		return ""
	}
	switch stage {
	case endminworkflow.StageResearch:
		return "research"
	case endminworkflow.StageDesign:
		return "design"
	case endminworkflow.StagePlan:
		return "plan"
	case endminworkflow.StageExecute:
		return "execute"
	}
	return ""
}

type entrySet []spec.Entry

func (e entrySet) CustomEntries(customType string) []json.RawMessage {
	var out []json.RawMessage
	for _, entry := range e {
		if entry.Type == customType {
			out = append(out, slices.Clone(entry.Data))
		}
	}
	return out
}

func init() {
	prompt.Tools(WaitToolName, TodoToolName)
	prompt.Tools(WorkspaceToolNames...)
	prompt.Tools(PassthroughToolNames...)
}

var bridgeGuidance = prompt.New("core/bridgeGuidance", `Batch independent reads. When a call comes back as a job still running, end your turn with one short line: its result comes back to you as the next message. Use {{tool "worker_wait"}} only for a job you expect to finish within moments. Ask via {{tool "ask_user"}}. If nobody can answer, proceed on the safest assumption and record it.`)
