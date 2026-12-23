package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/housekeeping"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// backendBuffer bounds what one backend subprocess may report back, mirroring the
// worker command buffer so a chatty agent cannot exhaust memory.
const backendBuffer = 1 << 20

// defaultRuntimeKey is the placeholder key the workflow pool uses for a runtime
// it starts before it knows which model the run will use. A manager asked for it
// answers with the run's default backend, not with a backend literally named
// "default".
const defaultRuntimeKey = "default"

// policy is the run policy every backend of this Core is built with. Antigravity
// and acp are the only transports a deployment may forbid, and the registry
// enforces the answer for catalogs, runnability, runtimes and workers alike.
func (c *Core) policy() agent.BackendPolicy {
	return agent.BackendPolicy{
		DisableAntigravity: c.opts.withoutAntigravity,
		DisableACP:         c.opts.withoutACP,
	}
}

// mergeExtraProviders overlays the providers registered through WithProvider on
// top of the configured ones. The clone keeps the loaded configuration a caller
// handed in untouched, so a Core never mutates shared state.
func (c *Core) mergeExtraProviders(cfg spec.ModelConfig) spec.ModelConfig {
	if len(c.opts.extraProviders) == 0 {
		return cfg
	}
	cfg.Providers = maps.Clone(cfg.Providers)
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]spec.Provider, len(c.opts.extraProviders))
	}
	for name, provider := range c.opts.extraProviders {
		cfg.Providers[name] = provider
	}
	return cfg
}

// registry builds the provider table for one configuration: every api,
// antigravity and acp provider the config knows about, gated by the run policy, so
// the rest of a run can treat them all as models.
func (c *Core) registry(cfg spec.ModelConfig) *agent.BackendRegistry {
	return agent.NewBackendRegistry(c.backendDeps(cfg))
}

// liveRegistry is the provider table of a run: it follows the model config
// in the settings, so providers changed there apply to the open run.
func (c *Core) liveRegistry(cfg spec.ModelConfig) *agent.BackendRegistry {
	deps := c.backendDeps(cfg)
	deps.Source = c.liveModelConfig
	return agent.NewBackendRegistry(deps)
}

// liveModelConfig is the model config a run uses, as the settings hold it now.
func (c *Core) liveModelConfig() (spec.ModelConfig, error) {
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		return spec.ModelConfig{}, err
	}
	return c.mergeExtraProviders(cfg), nil
}

func (c *Core) backendDeps(cfg spec.ModelConfig) agent.BackendDeps {
	return agent.BackendDeps{
		Config:     c.mergeExtraProviders(cfg),
		Policy:     c.policy(),
		AgentDir:   c.opts.agentDir,
		Secrets:    c.secrets(),
		Doer:       c.opts.doer,
		AgyPath:    c.opts.agyPath,
		Runner:     c.commandRunner(),
		Starter:    c.opts.starter,
		Logger:     c.opts.logger,
		AgyCatalog: c.agyCatalogDiscovery(),
	}
}

// agyCatalogDiscovery is the agy model discovery the registry uses. It answers
// from one cached catalog, so `agy models` runs once per Core instead of once per
// listing request.
//
// An in-process fake starter with no command runner is a test seam: there is no
// real host `agy` to ask, and the registry must not spawn one. Discovery answers
// empty instead, which lets Core.Models fall back to the fake starter's own
// advertised models and never touch the host binary.
func (c *Core) agyCatalogDiscovery() func(context.Context) ([]spec.Model, error) {
	if c.opts.starter != nil && c.opts.runner == nil {
		return func(context.Context) ([]spec.Model, error) { return nil, nil }
	}
	cmd := c.opts.agyPath
	if cmd == "" {
		cmd = "agy"
	}
	// A configured agy path that does not exist, or a host without agy installed,
	// is not an error here: discovery answers empty and the caller falls back to
	// the catalog it already has. What matters is that nothing is ever spawned from
	// $PATH on behalf of a path the caller explicitly chose.
	if _, err := exec.LookPath(cmd); err != nil {
		return func(context.Context) ([]spec.Model, error) { return nil, nil }
	}
	catalog := c.AgyCatalog()
	return catalog.Models
}

// secrets is the store API keys are read from, or nil when no settings store is
// configured.
func (c *Core) secrets() llm.SecretSource {
	if c.opts.settings == nil {
		return nil
	}
	return c.opts.settings
}

// commandRunner adapts the workflow runner to the narrow command runner the
// backends use. It returns nil when no runner is configured, which lets the
// backends fall back to running real subprocesses.
func (c *Core) commandRunner() agent.BackendCommandRunner {
	runner := c.runner()
	if runner == nil {
		return nil
	}
	return backendCommandRunner{runner: runner}
}

// backendCommandRunner runs one captured subprocess for a backend that needs a
// command: an agy model listing or an agy worker turn.
type backendCommandRunner struct {
	runner adapter.Runner
}

// Run executes the command and returns its captured output, forwarding stdin so a
// prompt can travel either way.
func (r backendCommandRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	opts := adapter.RunOpts{Cwd: cwd, MaxBuffer: backendBuffer}
	if stdin != "" {
		opts.Stdin = strings.NewReader(stdin)
	}
	result, err := r.runner.Run(ctx, name, args, opts, nil)
	return result.Stdout, result.Stderr, err
}

// runtimeManager is the workflow view of the backend registry. The host asks it
// which runtime serves a model and how to start it, and never learns which
// transport answered.
type runtimeManager struct {
	core  *Core
	reg   *agent.BackendRegistry
	runID string
	cwd   string
	// addDirs are the run's own directories; those of the add_dirs setting
	// join them as it is when a runtime starts.
	addDirs []string
	// onStart, when set, receives every runtime this manager starts, both during
	// workflow.New and later when a stage switches models. It is how the run
	// subscribes to events and answers permissions on runtimes it never started
	// itself. It is read under mu because a runtime may start before the run
	// exists and other runtimes may start later from a model switch.
	mu      sync.Mutex
	onStart func(*agent.Runtime)
	// scope is where the host files its records, once it exists.
	scope func() metrics.CallScope
}

var _ RuntimeManager = (*runtimeManager)(nil)

// dirs are the run's directories with those of the add_dirs setting now.
func (m *runtimeManager) dirs() []string {
	return fspath.NormalizeDirs(m.addDirs, m.core.settingDirs())
}

// Resolve maps a model key to the runtime that serves it and the model id the
// transport expects.
func (m *runtimeManager) Resolve(modelKey string) (string, string, error) {
	b, ref, err := m.reg.Resolve(modelKey)
	if err != nil {
		return "", "", err
	}
	return b.RuntimeKey(), b.WireModel(ref.ID), nil
}

// Start prepares and starts the runtime a model key needs. A bare runtime key is
// matched against the registry so a caller that already resolved the key does not
// have to resolve the model again. When the caller knows neither a runtime nor a
// model — the first session of a run that picks its model later — the first
// policy-allowed backend starts, preferring antigravity, and the returned handle
// names the key it started so the host can reuse it.
func (m *runtimeManager) Start(ctx context.Context, runtimeKey string, modelKey string) (RuntimeHandle, error) {
	b, err := m.backend(runtimeKey, modelKey)
	if err != nil {
		return RuntimeHandle{}, err
	}
	spec, err := b.PrepareRuntime(ctx, m.runtimeEnv(ctx, b.Name()))
	if err != nil {
		return RuntimeHandle{}, err
	}
	rt, err := m.core.newRuntimeFromSpec(ctx, spec, m.cwd, m.dirs())
	if err != nil {
		if spec.Cleanup != nil {
			spec.Cleanup()
		}
		return RuntimeHandle{}, err
	}
	// The run attaches here, so a runtime started by a model switch mid-run is
	// subscribed and can answer permissions like the first one. A runtime started
	// before the run exists is buffered by the callback itself.
	if cb := m.callback(); cb != nil {
		cb(rt)
	}
	return RuntimeHandle{
		Runtime: rt,
		Profile: profileForSpec(spec),
		Cleanup: spec.Cleanup,
		Key:     b.RuntimeKey(),
	}, nil
}

// StartWorker starts a process of its own for an agent worker. It is not
// reported to the run, whose events are those of the main session.
func (m *runtimeManager) StartWorker(ctx context.Context, modelKey, cwd string, agentSpec agent.AgyAgentSpec) (RuntimeHandle, string, error) {
	b, ref, err := m.reg.Resolve(modelKey)
	if err != nil {
		return RuntimeHandle{}, "", err
	}
	id, err := base.RandomHex(4)
	if err != nil {
		return RuntimeHandle{}, "", err
	}
	env := m.runtimeEnv(ctx, b.Name())
	env.RunID, env.AgentSpec, env.Cwd, env.AddDirs = m.runID+id, agentSpec, cwd, nil
	spec, err := b.PrepareRuntime(ctx, env)
	if err != nil {
		return RuntimeHandle{}, "", err
	}
	rt, err := m.core.newRuntimeFromSpec(ctx, spec, cwd, nil)
	if err != nil {
		if spec.Cleanup != nil {
			spec.Cleanup()
		}
		return RuntimeHandle{}, "", err
	}
	return RuntimeHandle{Runtime: rt, Profile: profileForSpec(spec), Cleanup: spec.Cleanup, Key: b.RuntimeKey()}, b.WireModel(ref.ID), nil
}

// callback is the start hook the owning run installed, read under the manager
// lock so a run can install it while a runtime is starting.
func (m *runtimeManager) callback() func(*agent.Runtime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.onStart
}

// setCallback installs the hook every runtime this manager starts is reported
// to.
func (m *runtimeManager) setCallback(cb func(*agent.Runtime)) {
	m.mu.Lock()
	m.onStart = cb
	m.mu.Unlock()
}

// Models lists every model the run may use.
func (m *runtimeManager) Models(ctx context.Context) ([]spec.Model, error) {
	return m.reg.Models(ctx)
}

// Runnable is the failover predicate for every model of the run.
func (m *runtimeManager) Runnable(ctx context.Context) failover.Runnable {
	return m.reg.Runnable(ctx)
}

// backend returns the backend a model key resolves to, falling back to a lookup by
// runtime key when the caller only knows which runtime it needs. With neither, the
// run's default backend answers: antigravity when the policy allows it, otherwise
// the first allowed backend, so a run always has somewhere to start.
func (m *runtimeManager) backend(runtimeKey, modelKey string) (agent.Backend, error) {
	if strings.TrimSpace(modelKey) != "" {
		b, _, err := m.reg.Resolve(modelKey)
		return b, err
	}
	key := strings.TrimSpace(runtimeKey)
	if key == "" || key == defaultRuntimeKey {
		// The pool asks for its placeholder key when it has no model to resolve
		// yet; that is a request for the run's default backend, not a lookup.
		if b, ok := m.defaultBackend(); ok {
			return b, nil
		}
		return nil, fmt.Errorf("%w: no backend is allowed for this run", ErrNoRuntime)
	}
	for _, b := range m.reg.Backends() {
		if b.RuntimeKey() == key {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: no backend serves the runtime %q", ErrNoRuntime, key)
}

// defaultBackend is the backend a run starts when it has no model to resolve.
func (m *runtimeManager) defaultBackend() (agent.Backend, bool) {
	return defaultBackendFor(m.reg)
}

// defaultBackendFor is the backend a run uses when it has no model to resolve.
// Antigravity leads because it is the historical default, and every other allowed
// backend follows in registry order so a run without agy still starts.
func defaultBackendFor(reg *agent.BackendRegistry) (agent.Backend, bool) {
	backends := reg.Backends()
	allowed := func(b agent.Backend) bool {
		if ok, _ := reg.Policy().IsAllowed(b.Name(), b.Kind()); !ok {
			return false
		}
		return !reg.Config().Excluded(b.Name())
	}
	for _, b := range backends {
		if b.Kind() == agent.KindAntigravity && allowed(b) {
			return b, true
		}
	}
	for _, b := range backends {
		if allowed(b) {
			return b, true
		}
	}
	return nil, false
}

// probeRuntime starts the runtime a model probe asks for its catalog. The run's
// default backend answers — the same backend a run with no model to resolve
// starts — so listing models needs no driver at all.
func (c *Core) probeRuntime(ctx context.Context, dir string) (*agent.Runtime, func(), error) {
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		return nil, nil, err
	}
	b, ok := defaultBackendFor(c.registry(cfg))
	if !ok {
		return nil, nil, fmt.Errorf("%w: no backend is allowed for this run", ErrNoRuntime)
	}
	spec, err := b.PrepareRuntime(ctx, c.probeEnv(dir))
	if err != nil {
		return nil, nil, err
	}
	rt, err := c.newRuntimeFromSpec(ctx, spec, dir, nil)
	if err != nil {
		if spec.Cleanup != nil {
			spec.Cleanup()
		}
		return nil, nil, err
	}
	cleanup := spec.Cleanup
	if cleanup == nil {
		cleanup = func() {}
	}
	return rt, cleanup, nil
}

// probeEnv is the runtime environment a model probe hands a backend. RunID is
// empty on purpose: a probe only lists models, so no backend may install a custom
// agent profile for it.
func (c *Core) probeEnv(dir string) agent.RuntimeEnv {
	return agent.RuntimeEnv{
		AgentDir:    c.opts.agentDir,
		Home:        c.opts.home,
		Cwd:         dir,
		Env:         c.env(),
		AgentSpec:   AgentSpec(),
		ModelConfig: c.modelConfigLoader(),
		Secrets:     c.secrets(),
		Doer:        c.opts.doer,
		Runner:      c.commandRunner(),
		Logger:      c.opts.logger,
	}
}

// runtimeEnv is what a backend may need to prepare this run's runtime.
func (m *runtimeManager) runtimeEnv(ctx context.Context, provider string) agent.RuntimeEnv {
	return agent.RuntimeEnv{
		Account:     llm.AccountFor(ctx, provider),
		RunID:       m.runID,
		AgentDir:    m.core.opts.agentDir,
		Home:        m.core.opts.home,
		Cwd:         m.cwd,
		AddDirs:     m.dirs(),
		Env:         m.core.env(),
		AgentSpec:   AgentSpec(),
		ModelConfig: m.core.modelConfigLoader(),
		Secrets:     m.core.secrets(),
		Doer:        m.core.opts.doer,
		Runner:      m.core.commandRunner(),
		Logger:      m.core.opts.logger,
		Metrics:     m.recorder(),
	}
}

// profileForSpec recovers the agent profile a backend installed for this run, so
// the host can verify that agy did not fall back to its default agent. Backends
// without a profile return nil.
func profileForSpec(spec agent.RuntimeSpec) *agent.AgyProfile {
	if strings.TrimSpace(spec.Agent) == "" && strings.TrimSpace(spec.LogFile) == "" {
		return nil
	}
	return &agent.AgyProfile{Name: spec.Agent, GeminiDir: spec.GeminiDir, LogFile: spec.LogFile}
}

// newRuntimeFromSpec starts one agent runtime from a transport-neutral backend
// spec. It is the single place a run turns a runtime key into a process, so api,
// antigravity and acp runtimes are started identically.
func (c *Core) newRuntimeFromSpec(ctx context.Context, spec agent.RuntimeSpec, cwd string, addDirs []string) (*agent.Runtime, error) {
	starter := spec.Starter
	if starter == nil {
		// A backend that brings no starter of its own (antigravity) uses the
		// caller's, which is how a test seam reaches an agy runtime.
		starter = c.opts.starter
	}
	scratchDir := filepath.Join(c.opts.agentDir, "tmp")
	if c.opts.withoutScratch {
		scratchDir = ""
	}
	var created, resumed func(string)
	var unused func([]string)
	if spec.GeminiDir != "" {
		created = func(id string) { housekeeping.NoteSession(c.opts.agentDir, c.opts.logger, id) }
		resumed = func(id string) { housekeeping.NoteResumed(c.opts.agentDir, c.opts.logger, id) }
		unused = func(ids []string) { housekeeping.NoteUnused(c.opts.agentDir, c.opts.logger, ids) }
	}
	return agent.New(ctx, agent.Options{
		Created:              created,
		Resumed:              resumed,
		Unused:               unused,
		Path:                 spec.Path,
		Args:                 spec.Args,
		RawArgs:              spec.RawArgs,
		Dir:                  cwd,
		Env:                  c.subprocessEnv(spec.Env),
		ScratchDir:           scratchDir,
		AddDirs:              addDirs,
		Agent:                spec.Agent,
		GeminiDir:            spec.GeminiDir,
		LogFile:              spec.LogFile,
		ExpectVersion:        spec.ExpectVersion,
		Starter:              starter,
		FileSystem:           c.fileSystem(),
		CancelGraceNow:       c.cancelGraceNow,
		PermissionTimeoutNow: c.permissionTimeoutNow,
		Logger:               c.opts.logger,
	})
}

// pinList puts the pinned model in front of a stage list, dropping the pin when it
// is empty and duplicating nothing.
func pinList(pin string, list []string) []string {
	out := make([]string, 0, len(list)+1)
	seen := make(map[string]bool, len(list)+1)
	for _, model := range append([]string{pin}, list...) {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}

// preflightLead checks that role's pool, the one leading the run's first
// session, has at least one runnable model. Every model key is answered by the same runnable
// predicate, so an api, antigravity and acp model are all just models here.
func preflightLead(ctx context.Context, cfg spec.ModelConfig, role spec.Role, pin string, runnable failover.Runnable) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if runnable == nil {
		runnable = func(string) (bool, string) { return true, "" }
	}
	list := pinList(pin, cfg.Pool(role))
	if len(list) == 0 {
		return &ErrLeadModel{Role: role}
	}
	attempts := make([]failover.Attempt, 0, len(list))
	for _, model := range list {
		if spec.IsPattern(model) {
			continue
		}
		ok, reason := runnable(model)
		if ok {
			return nil
		}
		attempts = append(attempts, failover.Attempt{Model: model, Reason: reason})
	}
	return &ErrLeadModel{Role: role, Attempts: attempts}
}

// primaryRuntimeKey addresses the runtime the host was created with. Every
// other pool entry is keyed by the runtime key a RuntimeManager resolves for a
// model, so one run can hold one runtime per provider without the host
// knowing which backend speaks to it.
const primaryRuntimeKey = ""

// defaultRuntimeKey addresses the runtime a host starts when it has no model to
// resolve, such as the first session of a run that picks its model later. A
// manager reports the real runtime key through RuntimeHandle.Key and the pool
// re-files the entry under it, so the default runtime is never started twice.
const workflowDefaultRuntimeKey = "default"

// RuntimeHandle is one started runtime together with the resources the host
// must release once the run ends. Profile and Cleanup are optional: providers
// without an agent profile leave them nil. Key names the runtime the manager
// started when it knows it, which lets a runtime started on the host's behalf
// (a default runtime) be filed under the key later model lookups use.
type RuntimeHandle struct {
	Runtime *agent.Runtime
	Profile *agent.AgyProfile
	Cleanup func()
	Key     string
}

// RuntimeManager answers the only two questions the host needs about a model:
// which runtime serves it, and how to start that runtime. Antigravity, api and
// acp providers all answer them the same way, so the host never branches on a
// transport. Models and Runnable expose the same provider table to the parts of
// a run that list or preflight models.
type RuntimeManager interface {
	Resolve(modelKey string) (runtimeKey string, wireModel string, err error)
	Start(ctx context.Context, runtimeKey string, modelKey string) (RuntimeHandle, error)
	Models(ctx context.Context) ([]spec.Model, error)
	Runnable(ctx context.Context) failover.Runnable
}

// hostRuntime is one lazily started entry of the runtime pool. Entries are
// created on first use and started exactly once, so concurrent stage starts and
// failover retries share a single subprocess per runtime key.
type hostRuntime struct {
	key   string
	start func(context.Context, string) (RuntimeHandle, error)

	mu      sync.Mutex
	once    sync.Once
	rt      *agent.Runtime
	profile *agent.AgyProfile
	cleanup func()
	sub     *agent.Subscription
	// resolved is the runtime key the manager reported for this entry when it
	// started. A default runtime started without a model is filed under a
	// placeholder key, and the resolved key is how later model lookups find it
	// again instead of starting a second process.
	resolved string
	err      error
}

// label names the runtime in messages by the key the manager resolved for it,
// falling back to the placeholder key of a runtime started on the host's behalf.
func (hr *hostRuntime) label() string {
	if key := hr.runtimeKey(); key != "" {
		return key
	}
	return workflowDefaultRuntimeKey
}

// runtimeKey is the key the manager reported when this entry started, or the
// pool key when the manager did not name one. A runtime started on the host's
// behalf is filed under a placeholder, so the reported key is what later model
// lookups match against.
func (hr *hostRuntime) runtimeKey() string {
	if hr == nil {
		return ""
	}
	hr.mu.Lock()
	defer hr.mu.Unlock()
	if hr.resolved != "" {
		return hr.resolved
	}
	return hr.key
}

func (hr *hostRuntime) runtime() *agent.Runtime {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	return hr.rt
}

func (hr *hostRuntime) profileOf() *agent.AgyProfile {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	return hr.profile
}

func (hr *hostRuntime) setSub(sub *agent.Subscription) {
	hr.mu.Lock()
	hr.sub = sub
	hr.mu.Unlock()
}

func (hr *hostRuntime) takeSub() *agent.Subscription {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	sub := hr.sub
	hr.sub = nil
	return sub
}

// release hands out the started resources once so Close can free them exactly
// once, even when several callers race to shut the host down.
func (hr *hostRuntime) release() (*agent.Runtime, *agent.AgyProfile, func()) {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	rt, profile, cleanup := hr.rt, hr.profile, hr.cleanup
	hr.cleanup = nil
	return rt, profile, cleanup
}

func (hr *hostRuntime) setErr(err error) {
	hr.mu.Lock()
	hr.err = err
	hr.mu.Unlock()
}

func (hr *hostRuntime) newSession(ctx context.Context, options agent.SessionOptions) (*agent.Session, error) {
	if hr == nil {
		return nil, ErrNoRuntime
	}
	rt := hr.runtime()
	if rt == nil {
		return nil, fmt.Errorf("%w: the %s runtime is not ready", ErrNoRuntime, hr.label())
	}
	return rt.NewSession(ctx, options)
}

func (h *Host) attach(rt *agent.Runtime, profile *agent.AgyProfile) {
	if rt == nil {
		return
	}
	rt.SetPolicy(agent.NewChain(append([]agent.PermissionPolicy{h.stagePolicy(profile)}, h.opts.Policies...)...))
	rt.SetVirtualFS(h)
	rt.SetGate(h.toModel)
	rt.SetSteeringSource(h.takeSteering)
}

func (h *Host) subscribe(hr *hostRuntime, rt *agent.Runtime) {
	if rt == nil {
		return
	}
	sub := rt.SubscribeStream()
	hr.setSub(sub)
	if !h.spawn(func() {
		defer base.Recover(func(err error) { h.emitError(h.SessionID(), err.Error()) })
		h.watch(sub)
	}) {
		sub.Unsubscribe()
	}
}

// allRuntimes is a stable snapshot of the pool in creation order. Callers take
// the snapshot so they never hold the pool lock while starting or closing a
// runtime. An entry filed under two keys (a default runtime later aliased to the
// key its manager reported) appears once.
func (h *Host) allRuntimes() []*hostRuntime {
	h.runtimesMu.Lock()
	defer h.runtimesMu.Unlock()
	out := make([]*hostRuntime, 0, len(h.runtimeOrder))
	seen := make(map[*hostRuntime]bool, len(h.runtimeOrder))
	for _, key := range h.runtimeOrder {
		hr, ok := h.runtimes[key]
		if !ok || seen[hr] {
			continue
		}
		seen[hr] = true
		out = append(out, hr)
	}
	return out
}

// primaryRuntime is the runtime the host was created with. It answers listings
// and messages before any manager has started a backend.
func (h *Host) primaryRuntime() *hostRuntime {
	h.runtimesMu.Lock()
	defer h.runtimesMu.Unlock()
	return h.runtimes[primaryRuntimeKey]
}

// ensureRuntime returns the pool entry for a runtime key, creating it with the
// supplied start function when the run has not used that backend yet. An entry
// already started under another key that reports this key is reused, so a
// default runtime and a model-resolved runtime share one process.
func (h *Host) ensureRuntime(key string, start func(context.Context, string) (RuntimeHandle, error)) *hostRuntime {
	h.runtimesMu.Lock()
	if hr, ok := h.runtimes[key]; ok {
		h.runtimesMu.Unlock()
		return hr
	}
	for _, hr := range h.runtimes {
		if hr.runtimeKey() == key {
			h.runtimes[key] = hr
			h.runtimeOrder = append(h.runtimeOrder, key)
			h.runtimesMu.Unlock()
			return hr
		}
	}
	hr := &hostRuntime{key: key, start: start}
	h.runtimes[key] = hr
	h.runtimeOrder = append(h.runtimeOrder, key)
	h.runtimesMu.Unlock()
	return hr
}

// managerStart binds a runtime key to the manager that starts it, so every
// entry of the pool starts through the same call.
func (h *Host) managerStart(key string) func(context.Context, string) (RuntimeHandle, error) {
	return func(ctx context.Context, modelKey string) (RuntimeHandle, error) {
		return h.opts.Runtimes.Start(ctx, key, modelKey)
	}
}

// startRuntime starts a pool entry at most once and attaches the host policy,
// virtual filesystem and event subscription to whatever runtime it produced.
func (h *Host) startRuntime(ctx context.Context, hr *hostRuntime, modelKey string) (*hostRuntime, error) {
	hr.once.Do(func() {
		if hr.start == nil {
			hr.setErr(fmt.Errorf("%w: no %s runtime is configured for this run", ErrNoRuntime, hr.label()))
			return
		}
		handle, err := hr.start(ctx, modelKey)
		if err != nil {
			hr.setErr(fmt.Errorf("the %s driver could not start: %w", hr.label(), err))
			return
		}
		if handle.Runtime == nil {
			hr.setErr(fmt.Errorf("the %s driver returned no runtime", hr.label()))
			return
		}
		hr.mu.Lock()
		hr.rt = handle.Runtime
		hr.profile = handle.Profile
		hr.cleanup = handle.Cleanup
		hr.resolved = strings.TrimSpace(handle.Key)
		hr.mu.Unlock()
		h.aliasRuntime(hr)
		h.attach(handle.Runtime, handle.Profile)
		h.subscribe(hr, handle.Runtime)
	})
	hr.mu.Lock()
	defer hr.mu.Unlock()
	if hr.err != nil {
		return nil, hr.err
	}
	return hr, nil
}

// aliasRuntime files a started entry under the runtime key its manager reported,
// so a runtime the host started without a model (the "default" entry) is found
// again by the model key that resolves to the same backend. An entry that is
// already present wins, because it may be the one a concurrent caller started.
func (h *Host) aliasRuntime(hr *hostRuntime) {
	key := hr.runtimeKey()
	if key == "" || key == hr.key {
		return
	}
	h.runtimesMu.Lock()
	defer h.runtimesMu.Unlock()
	if _, ok := h.runtimes[key]; ok {
		return
	}
	h.runtimes[key] = hr
	h.runtimeOrder = append(h.runtimeOrder, key)
}

// runtimeKeyFor reports which runtime a model key needs, without starting it.
// A host created with a pre-started runtime and no manager serves every model
// from that one runtime, so it answers with the primary key.
func (h *Host) runtimeKeyFor(modelKey string) (string, bool) {
	if h.opts.Runtimes == nil {
		return primaryRuntimeKey, true
	}
	key, _, err := h.opts.Runtimes.Resolve(modelKey)
	if err != nil {
		return "", false
	}
	return key, true
}

// serves reports whether a model key runs on an already started runtime.
func (h *Host) serves(hr *hostRuntime, modelKey string) bool {
	if hr == nil {
		return false
	}
	key, ok := h.runtimeKeyFor(modelKey)
	if !ok {
		return false
	}
	return hr.runtimeKey() == key
}

// runtimeForModel resolves a model key to the runtime that serves it and starts
// that runtime on first use. It also returns the wire model the transport
// expects, which drops the provider prefix for providers that address models by
// bare id. An empty model key starts a default runtime through the manager, which
// is what the first session of a run needs before the run has picked a model.
func (h *Host) runtimeForModel(ctx context.Context, modelKey string) (*hostRuntime, string, error) {
	ctx = h.accountCtx(ctx)
	if h.opts.Runtimes == nil {
		hr := h.primaryRuntime()
		if hr == nil {
			return nil, "", fmt.Errorf("%w: no runtime is configured for this run", ErrNoRuntime)
		}
		return hr, modelKey, nil
	}
	if strings.TrimSpace(modelKey) == "" {
		hr, err := h.defaultRuntime(ctx)
		return hr, "", err
	}
	key, wire, err := h.opts.Runtimes.Resolve(modelKey)
	if err != nil {
		return nil, "", err
	}
	hr := h.ensureRuntime(key, h.managerStart(key))
	started, err := h.startRuntime(ctx, hr, modelKey)
	if err != nil {
		return nil, "", err
	}
	return started, wire, nil
}

// defaultRuntime starts the runtime a host with no model to resolve works with.
// The manager picks a backend and reports which key it started, and the pool
// files the entry under that key so the first model switch reuses it instead of
// spawning a second process.
func (h *Host) defaultRuntime(ctx context.Context) (*hostRuntime, error) {
	hr := h.ensureRuntime(workflowDefaultRuntimeKey, h.managerStart(workflowDefaultRuntimeKey))
	return h.startRuntime(h.accountCtx(ctx), hr, "")
}

func (h *Host) activeRuntime() *hostRuntime {
	if hr := h.sess.runtimeOf(); hr != nil && hr.runtime() != nil {
		return hr
	}
	return h.primaryRuntime()
}

func (h *Host) ActiveRuntime() *agent.Runtime {
	hr := h.activeRuntime()
	if hr == nil {
		return nil
	}
	return hr.runtime()
}

// runtimeProvider names the provider a runtime key belongs to, so events can
// report which backend served a stage without the host tracking transports.
func runtimeProvider(hr *hostRuntime) string {
	key := hr.runtimeKey()
	if key == "" {
		return ""
	}
	provider, _, _ := strings.Cut(key, ":")
	return provider
}

func (h *Host) normalizeModel(id string) (string, bool) {
	key := strings.TrimSpace(id)
	if key == "" {
		return "", false
	}
	if h.opts.Runtimes != nil {
		if _, wire, err := h.opts.Runtimes.Resolve(key); err == nil {
			return wire, true
		}
		return "", false
	}
	return key, true
}

func (h *Host) profileFor(sessionID string) *agent.AgyProfile {
	for _, hr := range h.allRuntimes() {
		rt := hr.runtime()
		profile := hr.profileOf()
		if rt == nil || profile == nil {
			continue
		}
		if _, err := rt.Session(sessionID); err == nil {
			return profile
		}
	}
	return nil
}

// closeRuntimes unsubscribes every runtime the run started and closes them,
// releasing backend-owned resources once per runtime.
// restartRuntimes ends every agent process the manager started, so the next
// session starts a new one. Agents such as agy read the bridge's tool list
// once per process; a process kept across a workflow switch would go on
// showing the model the tools of the type before it.
func (h *Host) restartRuntimes(ctx context.Context) error {
	if h.opts.Runtimes == nil {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
	defer cancel()
	err := h.closeRuntimes(closeCtx)
	h.runtimesMu.Lock()
	h.runtimes = make(map[string]*hostRuntime, 2)
	h.runtimeOrder = nil
	h.runtimesMu.Unlock()
	return err
}

func (h *Host) closeRuntimes(ctx context.Context) error {
	entries := h.allRuntimes()
	for _, hr := range entries {
		if sub := hr.takeSub(); sub != nil {
			sub.Unsubscribe()
		}
	}
	var err error
	for _, hr := range entries {
		rt, _, cleanup := hr.release()
		if rt != nil {
			err = errors.Join(err, rt.Close(ctx))
		}
		if cleanup != nil {
			cleanup()
		}
	}
	return err
}

// recorder is what the run's runtimes record to: the core's collector, under
// the host's live scope once the host exists.
func (m *runtimeManager) recorder() metrics.Recorder {
	if m.core.metrics == nil {
		return nil
	}
	return telemetry.Scoped(otelmetrics.WrapRecorder(m.core.metrics, m.core.tracerProvider), m.liveScope)
}

func (m *runtimeManager) liveScope() metrics.CallScope {
	m.mu.Lock()
	live := m.scope
	m.mu.Unlock()
	if live == nil {
		return metrics.CallScope{}
	}
	return live()
}

// setScope names where the run's host files its records.
func (m *runtimeManager) setScope(live func() metrics.CallScope) {
	m.mu.Lock()
	m.scope = live
	m.mu.Unlock()
}

const (
	agentWorkerPrefix  = "endmin-"
	agentWorkerPrompts = 3

	agentWorkerSubmit = "\n\nWhen you are done, call " + toolloop.SubmitToolName + " with your report. Text outside that call is not read."
	agentWorkerNudge  = "You ended your turn without a report. Call " + toolloop.SubmitToolName + " now with what you have."
)

var ErrAgentWorker = errors.New("workflow: the agent worker is not restricted to the harness's tools")

type workerRuntimes interface {
	StartWorker(ctx context.Context, modelKey, cwd string, agentSpec agent.AgyAgentSpec) (RuntimeHandle, string, error)
}

func (h *Host) runAgentLoop(ctx context.Context, model string, loop *toolloop.Loop) (output spec.StageOutput, err error) {
	manager, ok := h.opts.Runtimes.(workerRuntimes)
	if !ok {
		return output, fmt.Errorf("%w: no agent process can be started for %s", ErrNoRuntime, model)
	}
	if loop.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = base.WithPatience(ctx, loop.Deadline)
		defer cancel()
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	loop.AgentDir = h.opts.AgentDir
	server, err := loop.Serve()
	if err != nil {
		return output, err
	}
	tools := toolloop.WithWaiting(ctx, server, WaitToolName, h.callBudgetValue())
	defer func() {
		stop(nil)
		tools.Close()
		err = errors.Join(err, server.Close())
	}()
	name := agentWorkerPrefix + string(loop.Stage)
	socket, err := newBridge(ctx, h, name, tools)
	if err != nil {
		return output, err
	}
	closing := func(release func(context.Context) error) {
		stop(nil)
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
		defer cancel()
		if closeErr := release(closeCtx); closeErr != nil {
			h.log.Warn("workflow: stop an agent worker", "model", model, "error", closeErr)
		}
	}
	defer closing(socket.Close)

	offered := tools.Tools()
	names := make([]string, 0, len(offered))
	for _, tool := range offered {
		names = append(names, tool.Name)
	}
	handle, wire, err := manager.StartWorker(ctx, model, loop.Workspace, agent.AgyAgentSpec{
		Name:        name,
		Description: "Endmin worker restricted to the tools the harness gives it.",
		Server:      name,
		Tools:       names,
		Body:        prompt.Join(agentWorkerBody.With(map[string]any{"Server": name}), describeTools(offered)),
	})
	if err != nil {
		return output, err
	}
	rt := handle.Runtime
	if handle.Cleanup != nil {
		defer handle.Cleanup()
	}
	defer closing(rt.Close)
	rt.SetGate(h.toModel)
	rt.SetPolicy(agentWorkerPolicy(name))

	events := rt.Subscribe()
	usageCtx := metrics.WithScope(h.metricsCtx(ctx), metrics.CallScope{Stage: string(loop.Stage), Operation: "agent_worker"})
	var watching sync.WaitGroup
	watching.Go(func() {
		said := workerSaid{emit: loop.OnEvent}
		defer said.flush()
		turn := turnUsage{started: time.Now()}
		for event := range events.Events() {
			if loop.OnAlive != nil {
				loop.OnAlive()
			}
			said.observe(event)
			if turn.firstOut.IsZero() && agentOutput(event.Type) {
				turn.firstOut = time.Now()
			}
			switch event.Type {
			case agent.EventTurnStart:
				turn = turnUsage{started: time.Now()}
			case agent.EventUsage:
				turn.metered = h.recordWorkerUsage(usageCtx, model, event.Data) || turn.metered
			case agent.EventTurnEnd:
				h.recordWorkerTurn(usageCtx, model, event.Data, turn)
				turn = turnUsage{started: time.Now()}
			}
			if tool, native := workerNativeTool(name, event); native {
				stop(fmt.Errorf("%w: it called %s", ErrAgentWorker, tool))
			}
		}
	})
	defer watching.Wait()
	defer events.Unsubscribe()

	session, err := rt.NewSession(ctx, agent.SessionOptions{
		Cwd:          loop.Workspace,
		SystemPrompt: loop.SystemPrompt,
		Model:        wire,
		Effort:       loop.Effort,
		McpServers:   []acp.McpServer{socket.Server()},
	})
	if err != nil {
		return output, err
	}
	if err := h.confirmRestricted(ctx, handle.Profile); err != nil {
		return output, err
	}
	prompt := loop.Prompt + agentWorkerSubmit
	for range agentWorkerPrompts {
		_, promptErr := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(prompt)})
		output, done, err := server.Output()
		switch {
		case context.Cause(ctx) != nil:
			return spec.StageOutput{}, context.Cause(ctx)
		case done || err != nil:
			return output, err
		case promptErr != nil:
			return spec.StageOutput{}, promptErr
		}
		if message := session.ErrorMessage(); message != "" {
			return spec.StageOutput{}, errors.New(message)
		}
		if text := strings.TrimSpace(session.LastAssistantText()); loop.Stage == spec.StageBrief && text != "" {
			return spec.StageOutput{Stage: loop.Stage, Outcome: spec.OutcomeAdvance, Markdown: text}, nil
		}
		prompt = agentWorkerNudge
	}
	return spec.StageOutput{}, toolloop.ErrNoSubmission
}

// workerSaid turns an agent worker's streamed thinking and text into whole
// loop steps, as a worker on the API reports them.
type workerSaid struct {
	emit func(toolloop.LoopEvent)
	kind string
	// text is reused across steps, so a step costs only the string it emits.
	text []byte
}

func (w *workerSaid) observe(event agent.Event) {
	kind := ""
	switch event.Type {
	case agent.EventThoughtChunk:
		kind = toolloop.LoopThinking
	case agent.EventMessageChunk:
		kind = toolloop.LoopText
	case agent.EventToolCall, agent.EventToolCallUpdate, agent.EventTurnEnd:
		w.flush()
		return
	default:
		return
	}
	chunk, ok := event.Data.(agent.TextChunk)
	if !ok || chunk.Content.Type != "text" {
		return
	}
	if kind != w.kind {
		w.flush()
		w.kind = kind
	}
	w.text = append(w.text, chunk.Content.Text...)
}

func (w *workerSaid) flush() {
	if text := bytes.TrimSpace(w.text); len(text) > 0 && w.emit != nil {
		w.emit(toolloop.LoopEvent{Kind: w.kind, Text: string(text)})
	}
	w.text = w.text[:0]
	w.kind = ""
}

func describeTools(tools []mcp.Tool) prompt.Text {
	var text base.TextBuffer
	described := false
	for _, tool := range tools {
		if !tool.Meta.AlwaysLoad {
			text.Addf("\n- %s: %s\n  %s\n", tool.Name, base.OneLine(tool.Description), tool.InputSchema)
			described = true
		}
	}
	if !described {
		return prompt.Text{}
	}
	return toolsPrompt.With(map[string]any{"Tools": text.String()})
}

var (
	agentWorkerBody = prompt.New("core/agentWorkerBody", "You are a worker of the Endmin harness. The only tools that exist are those of the MCP server {{.Server}}; every native tool is off, so do not look for files, shells or resources any other way. "+
		"A call that takes long comes back with a job id: pass it to {{tool \"worker_wait\"}}. Work alone in this turn, without subagents or background tasks, and finish by calling {{tool \"submit_output\"}}.", "Server")
	toolsPrompt = prompt.New("core/tools", "## Tools\n\nUse exactly these argument names; the JSON schema of each tool's arguments follows its name.\n{{.Tools}}", "Tools")
)

func (h *Host) confirmRestricted(ctx context.Context, profile *agent.AgyProfile) error {
	if profile == nil {
		return fmt.Errorf("%w: its agent definition was not installed", ErrAgentWorker)
	}
	fell, err := h.pollFallback(ctx, profile, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAgentWorker, err)
	}
	if fell {
		return fmt.Errorf("%w: %w", ErrAgentWorker, agent.ErrAgyAgentFallback)
	}
	return nil
}

func agentWorkerPolicy(server string) agent.PermissionPolicy {
	return agent.PolicyFunc(func(_ context.Context, req agent.PermissionRequest) (agent.Decision, error) {
		call := req.Request.ToolCall
		if callsServer(server, call) || call.Kind == acp.ToolKindThink {
			return agent.Decision{Verdict: agent.VerdictAllow}, nil
		}
		return agent.Decision{Verdict: agent.VerdictReject, Reason: "a worker has only the tools of " + server}, nil
	})
}

func callsServer(server string, call acp.ToolCallUpdate) bool {
	if input, err := decodeInput(call.RawInput); err == nil {
		for _, key := range policy.BridgeServerKeys {
			if name, ok := input[key].(string); ok {
				return name == server
			}
		}
	}
	return slices.ContainsFunc([]string{call.Name, call.Title}, func(name string) bool {
		name = strings.TrimSpace(name)
		return strings.HasPrefix(name, "mcp__"+server+"__") || strings.HasPrefix(name, "mcp_"+server+"_") || strings.HasPrefix(name, server+"/")
	})
}

func (h *Host) recordWorkerUsage(ctx context.Context, model string, data any) bool {
	usage, ok := data.(acp.UsageUpdate)
	if !ok || usage.Meta == nil || usage.Meta.PromptTokens+usage.Meta.CompletionTokens == 0 {
		return false
	}
	h.recorder().RecordCall(ctx, h.usageCallRecord(model, usage))
	return true
}

func (h *Host) recordWorkerTurn(ctx context.Context, model string, data any, turn turnUsage) {
	end, ok := data.(agent.TurnEnd)
	if !ok || end.Usage == nil || turn.metered {
		return
	}
	provider, id := h.modelRef(model)
	if record, ok := turnCallRecord(provider, id, *end.Usage, turn); ok {
		h.recorder().RecordCall(ctx, record)
	}
}

func workerNativeTool(server string, event agent.Event) (string, bool) {
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || callsServer(server, call) {
		return "", false
	}
	return policy.NativeAgyTool(call)
}

var _ workerRuntimes = (*runtimeManager)(nil)
