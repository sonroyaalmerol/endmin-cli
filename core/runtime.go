package core

import (
	"context"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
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
func (c *Core) policy() backend.Policy {
	return backend.Policy{
		DisableAntigravity: c.opts.withoutAntigravity,
		DisableACP:         c.opts.withoutACP,
	}
}

// mergeExtraProviders overlays the providers registered through WithProvider on
// top of the configured ones. The clone keeps the loaded configuration a caller
// handed in untouched, so a Core never mutates shared state.
func (c *Core) mergeExtraProviders(cfg modelconfig.Config) modelconfig.Config {
	if len(c.opts.extraProviders) == 0 {
		return cfg
	}
	cfg.Providers = maps.Clone(cfg.Providers)
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]modelconfig.Provider, len(c.opts.extraProviders))
	}
	for name, provider := range c.opts.extraProviders {
		cfg.Providers[name] = provider
	}
	return cfg
}

// registry builds the provider table for one configuration: every api,
// antigravity and acp provider the config knows about, gated by the run policy, so
// the rest of a run can treat them all as models.
func (c *Core) registry(cfg modelconfig.Config) *backend.Registry {
	return backend.NewRegistry(backend.Deps{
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
	})
}

// agyCatalogDiscovery is the agy model discovery the registry uses. It answers
// from one cached catalog, so `agy models` runs once per Core instead of once per
// listing request.
//
// An in-process fake starter with no command runner is a test seam: there is no
// real host `agy` to ask, and the registry must not spawn one. Discovery answers
// empty instead, which lets Core.Models fall back to the fake starter's own
// advertised models and never touch the host binary.
func (c *Core) agyCatalogDiscovery() func(context.Context) ([]ports.Model, error) {
	if c.opts.starter != nil && c.opts.runner == nil {
		return func(context.Context) ([]ports.Model, error) { return nil, nil }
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
		return func(context.Context) ([]ports.Model, error) { return nil, nil }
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
func (c *Core) commandRunner() backend.CommandRunner {
	runner := c.runner()
	if runner == nil {
		return nil
	}
	return backendCommandRunner{runner: runner}
}

// backendCommandRunner runs one captured subprocess for a backend that needs a
// command: an agy model listing or an agy worker turn.
type backendCommandRunner struct {
	runner workflow.Runner
}

// Run executes the command and returns its captured output, forwarding stdin so a
// prompt can travel either way.
func (r backendCommandRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	opts := worker.RunOpts{Cwd: cwd, MaxBuffer: backendBuffer}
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
	core    *Core
	reg     *backend.Registry
	runID   string
	cwd     string
	addDirs []string
	// onStart, when set, receives every runtime this manager starts, both during
	// workflow.New and later when a stage switches models. It is how the run
	// subscribes to events and answers permissions on runtimes it never started
	// itself. It is read under mu because a runtime may start before the run
	// exists and other runtimes may start later from a model switch.
	mu      sync.Mutex
	onStart func(*agent.Runtime)
}

var _ workflow.RuntimeManager = (*runtimeManager)(nil)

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
func (m *runtimeManager) Start(ctx context.Context, runtimeKey string, modelKey string) (workflow.RuntimeHandle, error) {
	b, err := m.backend(runtimeKey, modelKey)
	if err != nil {
		return workflow.RuntimeHandle{}, err
	}
	spec, err := b.PrepareRuntime(ctx, m.runtimeEnv())
	if err != nil {
		return workflow.RuntimeHandle{}, err
	}
	rt, err := m.core.newRuntimeFromSpec(ctx, spec, m.cwd, m.addDirs)
	if err != nil {
		if spec.Cleanup != nil {
			spec.Cleanup()
		}
		return workflow.RuntimeHandle{}, err
	}
	// The run attaches here, so a runtime started by a model switch mid-run is
	// subscribed and can answer permissions like the first one. A runtime started
	// before the run exists is buffered by the callback itself.
	if cb := m.callback(); cb != nil {
		cb(rt)
	}
	return workflow.RuntimeHandle{
		Runtime: rt,
		Profile: profileForSpec(spec),
		Cleanup: spec.Cleanup,
		Key:     b.RuntimeKey(),
	}, nil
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
func (m *runtimeManager) Models(ctx context.Context) ([]ports.Model, error) {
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
func (m *runtimeManager) backend(runtimeKey, modelKey string) (backend.Backend, error) {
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
		return nil, fmt.Errorf("%w: no backend is allowed for this run", workflow.ErrNoRuntime)
	}
	for _, b := range m.reg.Backends() {
		if b.RuntimeKey() == key {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: no backend serves the runtime %q", workflow.ErrNoRuntime, key)
}

// defaultBackend is the backend a run starts when it has no model to resolve.
func (m *runtimeManager) defaultBackend() (backend.Backend, bool) {
	return defaultBackendFor(m.reg)
}

// defaultBackendFor is the backend a run uses when it has no model to resolve.
// Antigravity leads because it is the historical default, and every other allowed
// backend follows in registry order so a run without agy still starts.
func defaultBackendFor(reg *backend.Registry) (backend.Backend, bool) {
	backends := reg.Backends()
	allowed := func(b backend.Backend) bool {
		if ok, _ := reg.Policy().IsAllowed(b.Name(), b.Kind()); !ok {
			return false
		}
		return !reg.Config().Excluded(b.Name())
	}
	for _, b := range backends {
		if b.Kind() == backend.KindAntigravity && allowed(b) {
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
		return nil, nil, fmt.Errorf("%w: no backend is allowed for this run", workflow.ErrNoRuntime)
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
func (c *Core) probeEnv(dir string) backend.RuntimeEnv {
	return backend.RuntimeEnv{
		AgentDir:    c.opts.agentDir,
		Home:        c.opts.home,
		Cwd:         dir,
		Env:         c.env(),
		AgentSpec:   workflow.AgentSpec(),
		ModelConfig: c.modelConfigLoader(),
		Secrets:     c.secrets(),
		Doer:        c.opts.doer,
		Runner:      c.commandRunner(),
		Logger:      c.opts.logger,
	}
}

// runtimeEnv is what a backend may need to prepare this run's runtime.
func (m *runtimeManager) runtimeEnv() backend.RuntimeEnv {
	return backend.RuntimeEnv{
		RunID:       m.runID,
		AgentDir:    m.core.opts.agentDir,
		Home:        m.core.opts.home,
		Cwd:         m.cwd,
		AddDirs:     slices.Clone(m.addDirs),
		Env:         m.core.env(),
		AgentSpec:   workflow.AgentSpec(),
		ModelConfig: m.core.modelConfigLoader(),
		Secrets:     m.core.secrets(),
		Doer:        m.core.opts.doer,
		Runner:      m.core.commandRunner(),
		Logger:      m.core.opts.logger,
	}
}

// profileForSpec recovers the agent profile a backend installed for this run, so
// the host can verify that agy did not fall back to its default agent. Backends
// without a profile return nil.
func profileForSpec(spec backend.RuntimeSpec) *agyagent.Profile {
	if strings.TrimSpace(spec.Agent) == "" && strings.TrimSpace(spec.LogFile) == "" {
		return nil
	}
	return &agyagent.Profile{Name: spec.Agent, GeminiDir: spec.GeminiDir, LogFile: spec.LogFile}
}

// newRuntimeFromSpec starts one agent runtime from a transport-neutral backend
// spec. It is the single place a run turns a runtime key into a process, so api,
// antigravity and acp runtimes are started identically.
func (c *Core) newRuntimeFromSpec(ctx context.Context, spec backend.RuntimeSpec, cwd string, addDirs []string) (*agent.Runtime, error) {
	defaults := resolveRunDefaults(Task{}, c.opts, c.settingValues())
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
	return agent.New(ctx, agent.Options{
		Path:              spec.Path,
		Args:              spec.Args,
		RawArgs:           spec.RawArgs,
		Dir:               cwd,
		Env:               c.subprocessEnv(spec.Env),
		ScratchDir:        scratchDir,
		AddDirs:           addDirs,
		Agent:             spec.Agent,
		GeminiDir:         spec.GeminiDir,
		LogFile:           spec.LogFile,
		ExpectVersion:     spec.ExpectVersion,
		Starter:           starter,
		FileSystem:        c.opts.fileSystem,
		CancelGrace:       defaults.cancelGrace,
		PermissionTimeout: defaults.permissionTimeout,
		Logger:            c.opts.logger,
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

// preflightStagesWithRegistry checks that every workflow stage has at least one
// runnable model. Every model key is answered by the same runnable predicate, so
// an api, antigravity and acp model are all just models here.
func preflightStagesWithRegistry(ctx context.Context, cfg modelconfig.Config, pin string, runnable failover.Runnable) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if runnable == nil {
		runnable = func(string) (bool, string) { return true, "" }
	}
	for _, stage := range []string{
		modelconfig.StageResearch,
		modelconfig.StageDesign,
		modelconfig.StagePlan,
		modelconfig.StageExecute,
	} {
		list := pinList(pin, cfg.StageList(stage))
		if len(list) == 0 {
			return &ErrStageModel{Stage: stage}
		}
		attempts := make([]failover.Attempt, 0, len(list))
		usable := false
		for _, model := range list {
			if modelconfig.IsPattern(model) {
				continue
			}
			if ok, reason := runnable(model); ok {
				usable = true
				break
			} else {
				attempts = append(attempts, failover.Attempt{Model: model, Reason: reason})
			}
		}
		if !usable {
			return &ErrStageModel{Stage: stage, Attempts: attempts}
		}
	}
	return nil
}
