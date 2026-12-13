package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agycatalog"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/web"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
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

type Task struct {
	Text    string   `json:"text"`
	Cwd     string   `json:"cwd,omitempty"`
	AddDirs []string `json:"addDirs,omitempty"`
	Model   string   `json:"model,omitempty"`
	Pin     string   `json:"pin,omitempty"`
	Effort  string   `json:"effort,omitempty"`
	Resume  *Resume  `json:"resume,omitempty"`
}

type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type State struct {
	RunID    string         `json:"runId"`
	Driver   string         `json:"driver,omitempty"`
	Status   string         `json:"status"`
	Workflow workflow.State `json:"workflow"`
}

type Core struct {
	opts options

	mu     sync.Mutex
	runs   map[string]*Run
	order  []string
	closed bool
}

type Run struct {
	id           string
	core         *Core
	host         *workflow.Host
	rt           *agent.Runtime
	companion    *agent.Runtime
	bus          *pubsub.Bus[Event]
	sub          *Subscription
	agent        *agent.Subscription
	companionSub *agent.Subscription
	stop         context.CancelFunc
	profile      *agyagent.Profile
	driver       string
	provider     string
	model        string
	effort       string

	wg sync.WaitGroup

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
	if cfg.driver == nil {
		cfg.driver = AgyDriver(cfg.agyPath)
	}
	if cfg.withoutAntigravity {
		switch cfg.driver.Name() {
		case "api", "acp":
		default:
			return nil, ErrAntigravityOff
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
			cfg.logger.Warn("settings: migrate default.model", "error", err)
		} else if model != "" {
			cfg.logger.Info("settings: migrated default.model into roles.primary", "model", model)
		}
	}
	return &Core{
		opts: cfg,
		runs: make(map[string]*Run),
	}, nil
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

func (c *Core) StartRun(ctx context.Context, task Task) (*Run, error) {
	text := strings.TrimSpace(task.Text)
	if text == "" && task.Resume == nil {
		return nil, workflow.ErrEmptyTask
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
	c.mu.Unlock()
	cwd, err := pathguard.Cwd(task.Cwd)
	if err != nil {
		return nil, err
	}
	defaults := resolveRunDefaults(task, c.opts, c.settingValues())
	addDirs := defaults.addDirs
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	run, err := c.newRun(runCtx, cwd, addDirs, defaults)
	if err != nil {
		runCancel()
		return nil, err
	}
	run.stop = runCancel
	cleanup := func(cause error) error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		closeErr := run.Close(cleanupCtx)
		if closeErr == nil {
			return cause
		}
		return errors.Join(cause, closeErr)
	}
	hostOpts := workflow.Options{
		AgentDir:      c.opts.agentDir,
		Cwd:           cwd,
		AddDirs:       addDirs,
		Model:         run.model,
		Pin:           task.Pin,
		Effort:        run.effort,
		BridgeCommand: c.opts.bridge,
		AgentProfile:  run.profile,
		ProviderName:  run.provider,
		Logger:        c.opts.logger,
		Events:        run.workflowEvent,
		Policies:      c.policies(),
		Runner:        c.runner(),
		Env:           c.env(),
		Doer:          c.opts.doer,
		NoAntigravity: c.opts.withoutAntigravity,
		Driver:        c.opts.driver.Name(),
		Resume:        fromResume(task.Resume),
	}
	if c.opts.companion != nil {
		companion := c.opts.companion
		hostOpts.Companion = &workflow.CompanionRuntime{
			Driver: companion.Name(),
			Start: func(context.Context) (*agent.Runtime, *agyagent.Profile, error) {
				return c.startCompanion(runCtx, run, companion, cwd, addDirs, defaults)
			},
		}
	}
	if c.opts.settings != nil {
		client := web.New()
		client.Env = settings.EnvFunc(c.opts.settings, c.settingEnv())
		hostOpts.ModelConfig = c.modelConfig
		hostOpts.Secrets = c.opts.settings
		hostOpts.Skills = c.opts.settings
		hostOpts.Web = client
		if c.opts.driver.Name() == workflow.DriverAPI || c.opts.companion != nil {
			cfg, cfgErr := c.modelConfig()
			if cfgErr != nil {
				c.opts.logger.Warn("core: stage models", "error", cfgErr)
			} else {
				keys := llm.KeyResolver{Providers: cfg.Providers, AgentDir: c.opts.agentDir, Secrets: c.opts.settings}
				hostOpts.Runnable = compositeRunnable(inventory.APIRunnable(runCtx, cfg, keys), c.opts.driver.Name(), c.opts.companion)
			}
		}
	}
	host, err := workflow.New(runCtx, run.rt, hostOpts)
	if err != nil {
		return nil, cleanup(err)
	}
	run.host = host
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, cleanup(ErrClosed)
	}
	c.runs[run.id] = run
	c.order = append(c.order, run.id)
	c.mu.Unlock()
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
	if err := host.Start(task.Text); err != nil {
		return nil, cleanup(err)
	}
	return run, nil
}

func (c *Core) newRun(ctx context.Context, cwd string, addDirs []string, defaults runDefaults) (*Run, error) {
	id, err := idgen.RandomHex(8)
	if err != nil {
		return nil, err
	}
	driver := c.opts.driver
	cfg, err := driver.Prepare(ctx, c.driverEnv(id, cwd, addDirs, defaults.model))
	if err != nil {
		return nil, err
	}
	rt, err := c.newRuntime(ctx, cwd, addDirs, cfg, defaults, true)
	if err != nil {
		return nil, err
	}
	run := &Run{
		id:       id,
		core:     c,
		rt:       rt,
		bus:      pubsub.New[Event](pubsub.DefaultBuffer),
		profile:  cfg.profile,
		driver:   driver.Name(),
		provider: cfg.ProviderName,
		model:    defaults.model,
		effort:   defaults.effort,
	}
	run.sub = run.bus.Subscribe()
	run.agent = rt.Subscribe()
	run.wg.Go(func() {
		run.forward(ctx)
	})
	return run, nil
}

func (c *Core) driverEnv(runID, cwd string, addDirs []string, model string) DriverEnv {
	env := DriverEnv{
		RunID:    runID,
		AgentDir: c.opts.agentDir,
		Home:     c.opts.home,
		Cwd:      cwd,
		AddDirs:  addDirs,
		Model:    model,
		Logger:   c.opts.logger,
		Doer:     c.opts.doer,
	}
	if c.opts.driver != nil && c.opts.driver.Name() == workflow.DriverAPI && c.opts.companion != nil && c.opts.companion.Name() != workflow.DriverAPI {
		env.AgyAvailable = true
	}
	if c.opts.settings != nil {
		env.ModelConfig = c.modelConfig
		env.Secrets = c.opts.settings
	}
	return env
}

func (c *Core) startCompanion(ctx context.Context, run *Run, driver Driver, cwd string, addDirs []string, defaults runDefaults) (*agent.Runtime, *agyagent.Profile, error) {
	env := c.driverEnv(run.id, cwd, addDirs, pinForDriver(run.model, driver.Name()))
	env.Companion = true
	cfg, err := driver.Prepare(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	rt, err := c.newRuntime(ctx, cwd, addDirs, cfg, defaults, false)
	if err != nil {
		return nil, nil, err
	}
	if err := run.attachCompanion(ctx, rt); err != nil {
		return nil, nil, err
	}
	return rt, cfg.profile, nil
}

func pinForDriver(model, driver string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	if driver == workflow.DriverAPI {
		if modelconfig.IsAntigravity(model) || !strings.Contains(model, "/") {
			return ""
		}
		return model
	}
	if !modelconfig.IsAntigravity(model) && strings.Contains(model, "/") {
		return ""
	}
	return model
}

func compositeRunnable(api failover.Runnable, primary string, companion Driver) failover.Runnable {
	agyKind := primary != workflow.DriverAPI || (companion != nil && companion.Name() != workflow.DriverAPI)
	return func(model string) (bool, string) {
		if modelconfig.IsAntigravity(model) || !strings.Contains(model, "/") {
			if agyKind {
				return true, ""
			}
			return false, "the agy CLI is not available, so antigravity models cannot run"
		}
		if api == nil {
			return true, ""
		}
		return api(model)
	}
}

func (c *Core) newRuntime(ctx context.Context, cwd string, addDirs []string, cfg DriverConfig, defaults runDefaults, primary bool) (*agent.Runtime, error) {
	starter := cfg.Starter
	if primary && c.opts.starter != nil {
		starter = c.opts.starter
	}
	cfg.Env = c.subprocessEnv(cfg.Env)
	scratchDir := filepath.Join(c.opts.agentDir, "tmp")
	if c.opts.withoutScratch {
		scratchDir = ""
	}
	return agent.New(ctx, agent.Options{
		Path:              cfg.Path,
		Args:              cfg.Args,
		RawArgs:           cfg.RawArgs,
		Dir:               cwd,
		Env:               cfg.Env,
		ScratchDir:        scratchDir,
		AddDirs:           addDirs,
		Agent:             cfg.Agent,
		GeminiDir:         cfg.GeminiDir,
		LogFile:           cfg.LogFile,
		ExpectVersion:     cfg.ExpectVersion,
		Starter:           starter,
		FileSystem:        c.opts.fileSystem,
		CancelGrace:       defaults.cancelGrace,
		PermissionTimeout: defaults.permissionTimeout,
		Logger:            c.opts.logger,
	})
}

func (c *Core) runner() workflow.Runner {
	if c.opts.runner != nil {
		return c.opts.runner
	}
	if env := c.env(); env != nil {
		return workflow.ExecRunner(env)
	}
	return nil
}

func (c *Core) AgyCatalog() *agycatalog.AgyCatalog {
	runner := c.runner()
	if runner == nil {
		runner = worker.ExecRunner{}
	}
	return worker.NewAgyCatalog(runner)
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

func MinimalEnv() []string {
	allowed := func(key string) bool {
		switch key {
		case "PATH", "LANG", "TZ", "TERM":
			return true
		}
		return strings.HasPrefix(key, "LC_")
	}
	out := make([]string, 0, 8)
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || !allowed(key) {
			continue
		}
		out = append(out, entry)
	}
	return out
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

func (c *Core) Driver() string {
	return c.opts.driver.Name()
}

func (c *Core) Home() string {
	if !c.opts.homeSet {
		return ""
	}
	return c.opts.home
}

func (c *Core) Models(ctx context.Context) ([]Model, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	c.mu.Lock()
	runs := make([]*Run, 0, len(c.order))
	for _, v := range slices.Backward(c.order) {
		if run := c.runs[v]; run != nil {
			runs = append(runs, run)
		}
	}
	c.mu.Unlock()
	for _, run := range runs {
		available, err := run.host.AvailableModels(ctx)
		if err != nil || len(available) == 0 {
			continue
		}
		return c.filterModels(convertModels(available)), nil
	}
	return c.probeModels(ctx)
}

func (c *Core) filterModels(models []Model) []Model {
	if !c.opts.withoutAntigravity {
		return models
	}
	return slices.DeleteFunc(models, func(model Model) bool {
		return strings.HasPrefix(model.ID, "antigravity/")
	})
}

func (c *Core) probeModels(ctx context.Context) (models []Model, err error) {
	dir, err := os.MkdirTemp("", "endmin-cli-models-")
	if err != nil {
		return nil, err
	}
	defer errs.Join(&err, func() error {
		return os.RemoveAll(dir)
	})
	defaults := resolveRunDefaults(Task{}, c.opts, c.settingValues())
	probe, err := c.opts.driver.Prepare(ctx, c.driverEnv("", dir, nil, defaults.model))
	if err != nil {
		return nil, err
	}
	rt, err := c.newRuntime(ctx, dir, nil, probe, defaults, true)
	if err != nil {
		return nil, err
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	defer errs.Join(&err, func() error {
		return rt.Close(closeCtx)
	})
	session, err := rt.NewSession(ctx, agent.SessionOptions{Cwd: dir})
	if err != nil {
		return nil, err
	}
	return c.filterModels(sessionModels(session)), nil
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
	return err
}

func (c *Core) remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.runs, id)
	for i, existing := range c.order {
		if existing == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

func (r *Run) ID() string {
	return r.id
}

func (r *Run) Events() <-chan Event {
	return r.sub.Events()
}

func (r *Run) Subscribe() *Subscription {
	return r.bus.Subscribe()
}

func (r *Run) Steer(ctx context.Context, text string) error {
	return r.host.Input(ctx, text, DeliverAsSteer)
}

func (r *Run) FollowUp(ctx context.Context, text string) error {
	return r.host.Input(ctx, text, DeliverAsFollowUp)
}

func (r *Run) Abort(ctx context.Context) error {
	return r.host.Abort(ctx)
}

func (r *Run) RespondPermission(requestID, optionID string) error {
	rt := r.host.ActiveRuntime()
	if rt == nil {
		return ErrClosed
	}
	err := rt.RespondPermission(requestID, optionID)
	if err == nil || !errors.Is(err, agent.ErrNotFound) {
		return err
	}
	if other := r.host.OtherRuntime(); other != nil {
		return other.RespondPermission(requestID, optionID)
	}
	return err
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
	r.mu.Lock()
	closed, failed := r.closed, r.failed
	r.mu.Unlock()
	status := StatusRunning
	switch {
	case closed:
		status = StatusClosed
	case failed:
		status = StatusFailed
	case workflowState.Idle:
		status = StatusIdle
	}
	return State{RunID: r.id, Driver: r.driver, Status: status, Workflow: workflowState}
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
	companion := r.companion
	companionSub := r.companionSub
	r.mu.Unlock()
	if r.stop != nil {
		r.stop()
	}
	if r.agent != nil {
		r.agent.Unsubscribe()
	}
	if companionSub != nil {
		companionSub.Unsubscribe()
	}
	var err error
	if r.host != nil {
		err = errors.Join(err, r.host.Close(ctx))
	}
	if r.rt != nil {
		err = errors.Join(err, r.rt.Close(ctx))
	}
	if companion != nil {
		err = errors.Join(err, companion.Close(ctx))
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
	return err
}

func (r *Run) workflowEvent(event workflow.Event) {
	r.publishEvent(event.Type, event.SessionID, event.Time, event.Data)
}

func (r *Run) attachCompanion(ctx context.Context, rt *agent.Runtime) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		return errors.Join(ErrClosed, rt.Close(closeCtx))
	}
	r.companion = rt
	r.companionSub = rt.Subscribe()
	sub := r.companionSub
	r.mu.Unlock()
	r.wg.Go(func() {
		r.forwardFrom(ctx, sub)
	})
	return nil
}

func (r *Run) forward(ctx context.Context) {
	r.forwardFrom(ctx, r.agent)
}

func (r *Run) forwardFrom(ctx context.Context, sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			r.publishEvent(event.Type, event.SessionID, event.Time, event.Data)
		case <-ctx.Done():
			return
		}
	}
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
	r.bus.Publish(event)
}

func (r *Run) markFailed() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func convertModels(models []workflow.Model) []Model {
	out := make([]Model, 0, len(models))
	for _, model := range models {
		out = append(out, Model{ID: model.ID, Name: model.Name})
	}
	return out
}
