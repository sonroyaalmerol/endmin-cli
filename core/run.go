package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/skillsource"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"go.opentelemetry.io/otel/trace"
)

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

func WithRunStore() Option {
	return func(o *options) { o.runStore = true }
}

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
	history, said, err := runs.ReadConversation(c.opts.agentDir, id, meta.Info.Text)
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
