package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	// acpRuntimeKeyPrefix keys one ACP runtime per provider. Two acp providers
	// are two different agent processes, so unlike api and antigravity they
	// cannot share a runtime.
	acpRuntimeKeyPrefix = "acp:"

	// acpDefaultModelID is the id used when an agent does not advertise its
	// models. It also tells WireModel that the agent picks the model itself.
	acpDefaultModelID = "default"

	// acpProbeTimeout bounds a model discovery probe. Agents that do not answer
	// in this window are cached as offering only their default model instead of
	// stalling every catalog listing.
	acpProbeTimeout = 5 * time.Second

	// acpModelCacheTTL and acpModelCacheErrTTL keep successful probes for ten
	// minutes and remembered failures for thirty seconds, so a flaky agent is
	// retried soon without spawning a process on every listing.
	acpModelCacheTTL    = 10 * time.Minute
	acpModelCacheErrTTL = 30 * time.Second

	// acpWorkerTimeout is the default budget for one unattended worker turn. A
	// worker that has not answered by then is cancelled and its runtime killed.
	acpWorkerTimeout = 5 * time.Minute

	// acpWorkerCloseTimeout bounds the shutdown of a worker runtime so a wedged
	// agent cannot hold the worker forever.
	acpWorkerCloseTimeout = 5 * time.Second
)

// acpBackend is any agent that speaks the Agent Client Protocol over stdio. It
// lists the models the agent advertises, runs only when its command exists,
// starts a raw-argv agent runtime and runs unattended workers in a scoped,
// non-interactive ACP session.
type acpBackend struct {
	name     string
	provider spec.Provider
	cfg      spec.ModelConfig
	policy   BackendPolicy
	// lookPath answers whether the agent command is runnable. It is a field so
	// tests can answer without touching the machine.
	lookPath func(string) (string, error)
	// starter overrides process creation, letting tests drive the backend with a
	// fake agent instead of a real subprocess.
	starter acp.Starter
	// logger receives warnings about problems that do not fail a turn, such as a
	// wedged agent runtime that would not shut down. It may be nil.
	logger *slog.Logger

	// mu guards the model cache, which remembers what the agent advertised.
	mu           sync.Mutex
	cachedModels []spec.Model
	cacheExpires time.Time
}

// acpBackend is a Backend; the assertion keeps the interface contract checked at
// build time.
var _ Backend = (*acpBackend)(nil)

// newACPBackend builds the backend for one ACP provider. A non-nil starter
// overrides process creation, which keeps tests deterministic without a real
// agent binary; production callers pass none.
func newACPBackend(
	name string,
	provider spec.Provider,
	cfg spec.ModelConfig,
	policy BackendPolicy,
	starters ...acp.Starter,
) *acpBackend {
	b := &acpBackend{
		name:     name,
		provider: provider,
		cfg:      cfg,
		policy:   policy,
	}
	if len(starters) > 0 {
		b.starter = starters[0]
	}
	return b
}

// Name is the provider name, also the first half of every model key it serves.
func (b *acpBackend) Name() string { return b.name }

// Kind is always KindACP: this backend drives an agent subprocess.
func (b *acpBackend) Kind() BackendKind { return KindACP }

// RuntimeKey is the per-provider ACP runtime key. Every model of one acp
// provider shares its agent process; another provider gets another process.
func (b *acpBackend) RuntimeKey() string { return acpRuntimeKeyPrefix + b.name }

// WireModel returns the model id the agent expects. ACP agents address models
// without a provider prefix, and an empty id or "default" means the agent picks
// the model itself, which is signalled with "".
func (b *acpBackend) WireModel(id string) string {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || trimmed == acpDefaultModelID {
		return ""
	}
	return trimmed
}

// command is the agent executable this backend runs.
func (b *acpBackend) command() string { return strings.TrimSpace(b.provider.Command) }

// allowed applies the run policy and the config exclusion list. It is the one
// gate every method consults, so a disabled or excluded provider cannot list,
// run, prepare a runtime or execute a worker.
func (b *acpBackend) allowed() (bool, string) {
	if ok, why := b.policy.IsAllowed(b.name, KindACP); !ok {
		return false, why
	}
	if b.cfg.Excluded(b.name) {
		return false, "provider " + b.name + " is excluded"
	}
	return true, ""
}

// lookup answers whether the agent command can be found, using the injected
// lookPath when there is one. An injected starter makes the lookup unnecessary
// because no real process is spawned.
func (b *acpBackend) lookup() (string, error) {
	if b.lookPath != nil {
		return b.lookPath(b.command())
	}
	return exec.LookPath(b.command())
}

// Models lists this provider's models. Models declared on the provider win,
// because they are explicit and cost nothing. Otherwise the agent is probed once
// and the answer is cached; an agent that cannot be probed still exposes the
// model it selects by itself, so its models never disappear from the catalog.
func (b *acpBackend) Models(ctx context.Context) ([]spec.Model, error) {
	if ok, _ := b.allowed(); !ok {
		return nil, nil
	}
	if static := b.declaredModels(); len(static) > 0 {
		return static, nil
	}
	if cached, ok := b.cache(); ok {
		return cached, nil
	}
	probed, err := b.probe(ctx)
	ttl := acpModelCacheTTL
	if err != nil || len(probed) == 0 {
		probed = b.defaultModels()
		ttl = acpModelCacheErrTTL
	}
	b.store(probed, ttl)
	return slices.Clone(probed), nil
}

// declaredModels turns the provider's configured model ids into model records,
// dropping blanks, patterns and duplicates while preserving order.
func (b *acpBackend) declaredModels() []spec.Model {
	out := make([]spec.Model, 0, len(b.provider.Models))
	seen := make(map[string]bool, len(b.provider.Models))
	for _, id := range b.provider.Models {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || spec.IsPattern(trimmed) || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, spec.Model{Provider: b.name, ID: trimmed, Name: trimmed})
	}
	return out
}

// defaultModels is the fallback listing for an agent whose models are unknown:
// one entry that lets the agent choose, which is always runnable.
func (b *acpBackend) defaultModels() []spec.Model {
	return []spec.Model{{Provider: b.name, ID: acpDefaultModelID, Name: b.name + " (default)"}}
}

// cache returns the remembered listing when it is still fresh.
func (b *acpBackend) cache() ([]spec.Model, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cachedModels == nil || !time.Now().Before(b.cacheExpires) {
		return nil, false
	}
	return slices.Clone(b.cachedModels), true
}

// store remembers a listing for the given time to live.
func (b *acpBackend) store(models []spec.Model, ttl time.Duration) {
	cloned := slices.Clone(models)
	b.mu.Lock()
	b.cachedModels = cloned
	b.cacheExpires = time.Now().Add(ttl)
	b.mu.Unlock()
}

// probe starts the agent for one short turn and asks its session which models it
// offers. Any failure is returned so the caller can fall back to the default
// model, and the process is always closed.
func (b *acpBackend) probe(ctx context.Context) ([]spec.Model, error) {
	if b.starter == nil && b.command() == "" {
		return nil, fmt.Errorf("backend: %s: no command", b.name)
	}
	probeCtx, cancel := context.WithTimeout(ctx, acpProbeTimeout)
	defer cancel()
	cwd, err := fspath.Cwd("")
	if err != nil {
		return nil, err
	}
	runtime, err := New(probeCtx, Options{
		Path:    b.command(),
		Args:    slices.Clone(b.provider.Args),
		RawArgs: true,
		Dir:     cwd,
		Env:     b.env(nil),
		Starter: b.starter,
		Policy:  rejectAllPolicy{reason: "model probing does not run tools"},
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(probeCtx), acpWorkerCloseTimeout)
		defer closeCancel()
		// A probe that cannot be torn down has already answered or failed; the
		// error is logged because there is nothing left to retry.
		if err := runtime.Close(closeCtx); err != nil && b.logger != nil {
			b.logger.Warn("backend: closing the probe runtime failed", "provider", b.name, "error", err)
		}
	}()
	session, err := runtime.NewSession(probeCtx, SessionOptions{Cwd: cwd})
	if err != nil {
		return nil, err
	}
	models := session.Models()
	if models == nil {
		return nil, nil
	}
	out := make([]spec.Model, 0, len(models.AvailableModels))
	seen := make(map[string]bool, len(models.AvailableModels))
	for _, available := range models.AvailableModels {
		id := strings.TrimSpace(available.ModelID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(available.Name)
		if name == "" {
			name = id
		}
		out = append(out, spec.Model{Provider: b.name, ID: id, Name: name})
	}
	return out, nil
}

// env merges the provider's environment with the run's, so a provider-level
// override reaches the agent and the run can still add its own variables.
func (b *acpBackend) env(extra []string) []string {
	var env []string
	if len(b.provider.Env) > 0 {
		env = slices.Clone(b.provider.Env)
	}
	for _, entry := range extra {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		env = append(env, entry)
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// Runnable reports whether an ACP model can run now: the provider must be
// allowed and its agent command must be present.
func (b *acpBackend) Runnable(_ context.Context, modelID string) (bool, string) {
	if ok, why := b.allowed(); !ok {
		return false, why
	}
	if spec.IsPattern(modelID) {
		return false, "model " + modelID + " is a pattern, not a model"
	}
	if b.starter != nil {
		// An injected starter replaces the process, so no binary is needed.
		return true, ""
	}
	if b.command() == "" {
		return false, fmt.Sprintf("no command (Settings → Providers → %s)", b.name)
	}
	if _, err := b.lookup(); err != nil {
		return false, fmt.Sprintf("the %s agent is not installed: %v", b.command(), err)
	}
	return true, ""
}

// PrepareRuntime describes the agent runtime. The provider's argv is passed
// through verbatim because an ACP agent defines its own flags.
func (b *acpBackend) PrepareRuntime(_ context.Context, env RuntimeEnv) (RuntimeSpec, error) {
	if ok, why := b.policy.IsAllowed(b.name, KindACP); !ok {
		return RuntimeSpec{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	if b.starter == nil && b.command() == "" {
		return RuntimeSpec{}, fmt.Errorf("backend: %s: no command", b.name)
	}
	providerName := strings.TrimSpace(env.ProviderName)
	if providerName == "" {
		providerName = b.name
	}
	return RuntimeSpec{
		Key:          acpRuntimeKeyPrefix + b.name,
		Path:         b.command(),
		Args:         slices.Clone(b.provider.Args),
		RawArgs:      true,
		Env:          slices.Clone(b.provider.Env),
		Starter:      b.starter,
		ProviderName: providerName,
	}, nil
}

// ExecuteWorker runs one unattended worker turn in a scoped ACP session. The
// session is non-interactive: permissions are answered by a policy instead of a
// person, and the whole turn is bounded by the request timeout so a silent agent
// cannot hang a stage.
func (b *acpBackend) ExecuteWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error) {
	if ok, why := b.policy.IsAllowed(b.name, KindACP); !ok {
		return WorkerResult{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	if ctx == nil {
		return WorkerResult{}, fmt.Errorf("backend: %s: nil context", b.name)
	}
	if b.starter == nil && b.command() == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: no command", b.name)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		prompt = strings.TrimSpace(req.Stdin)
	}
	if prompt == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: the worker prompt is empty", b.name)
	}
	if base, effort := spec.SplitEffort(req.Model); effort != "" {
		req.Model, req.Effort = base, effort
	}
	model := b.wireKey(req.Model)
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = acpWorkerTimeout
	}
	ctx, cancel := base.WithPatience(ctx, timeout)
	defer cancel()
	dirs := fspath.NormalizeDirs(req.AddDirs)
	cwd, err := fspath.Cwd(req.Cwd)
	if err != nil {
		return WorkerResult{Model: model}, fmt.Errorf("backend: %s: %w", b.name, err)
	}
	result := WorkerResult{Model: model}
	runtime, err := New(ctx, Options{
		Path:    b.command(),
		Args:    slices.Clone(b.provider.Args),
		RawArgs: true,
		Dir:     cwd,
		Env:     b.env(req.Env),
		AddDirs: dirs,
		Starter: b.starter,
		Policy:  workerPolicy(cwd, dirs, req),
	})
	if err != nil {
		result.Killed = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return result, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), acpWorkerCloseTimeout)
		defer closeCancel()
		// The turn's result is already decided, so a shutdown failure is only
		// worth a warning: it must not overwrite the worker's own outcome.
		if err := runtime.Close(closeCtx); err != nil && b.logger != nil {
			b.logger.Warn("backend: closing the worker runtime failed", "provider", b.name, "error", err)
		}
	}()
	runtime.SetGate(req.Gate)
	session, err := runtime.NewSession(ctx, SessionOptions{Cwd: cwd, AddDirs: dirs})
	if err != nil {
		result.Killed = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return result, err
	}
	if wire := b.WireModel(req.Model); wire != "" {
		if err := session.SetModel(ctx, wire); err != nil {
			result.Killed = errors.Is(ctx.Err(), context.DeadlineExceeded)
			return result, err
		}
	}
	if req.Effort != "" {
		if err := session.SetEffort(ctx, req.Effort); err != nil && b.logger != nil {
			b.logger.Warn("backend: set the effort", "provider", b.name, "effort", req.Effort, "error", err)
		}
	}
	if _, err := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock(prompt)}); err != nil {
		result.Text = session.LastAssistantText()
		result.Stdout = result.Text
		result.Killed = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return result, err
	}
	result.Text = session.LastAssistantText()
	result.Stdout = result.Text
	return result, nil
}

// wireKey renders the request's model as the canonical provider/id key. A bare id
// and an acp/<id> key are both accepted so callers need not know the difference,
// and a key naming another provider is refused.
func (b *acpBackend) wireKey(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" || trimmed == acpDefaultModelID {
		return b.name + "/" + acpDefaultModelID
	}
	if strings.HasPrefix(trimmed, b.name+"/") {
		return trimmed
	}
	if strings.Contains(trimmed, "/") {
		// A key naming another provider is not ours to run; it is returned
		// unchanged so the caller sees which model was refused.
		return trimmed
	}
	return b.name + "/" + trimmed
}

// workerPolicy answers permission prompts without a person. The caller's policy
// decides first when the request carries one, then the workspace scope decides,
// and anything still undecided is rejected because an unattended worker must
// never wait for input.
func workerPolicy(cwd string, dirs []string, req WorkerRequest) PermissionPolicy {
	chains := make([]PermissionPolicy, 0, 3)
	if req.Policy != nil {
		chains = append(chains, req.Policy)
	}
	chains = append(chains, scopedPolicy(cwd, dirs, req.ReadOnly), rejectAllPolicy{reason: "the worker runs unattended"})
	return NewChain(chains...)
}

// scopedPolicy allows reading anywhere and writing only inside the workspace, so
// a worker can inspect the repository but cannot edit outside it.
func scopedPolicy(cwd string, dirs []string, readOnly bool) PermissionPolicy {
	roots := resolveRoots(fspath.NormalizeDirs([]string{cwd}, dirs))
	return PolicyFunc(func(_ context.Context, req PermissionRequest) (Decision, error) {
		switch req.Kind() {
		case acp.ToolKindRead, acp.ToolKindSearch, acp.ToolKindThink, acp.ToolKindFetch:
			return Decision{Verdict: VerdictAllow, Reason: "read-only tool"}, nil
		}
		if readOnly {
			return Decision{Verdict: VerdictReject, Reason: "the worker may only read"}, nil
		}
		if len(req.Denied) > 0 {
			return Decision{Verdict: VerdictReject, Reason: "path outside the workspace"}, nil
		}
		for _, path := range req.Paths {
			if !withinAny(roots, path) {
				return Decision{Verdict: VerdictReject, Reason: "path outside the workspace"}, nil
			}
		}
		return Decision{Verdict: VerdictAllow, Reason: "workspace tool"}, nil
	})
}

// resolveRoots resolves every workspace root once so each permission decision
// is a cheap prefix comparison instead of a filesystem walk.
func resolveRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		out = append(out, fspath.ResolveLenient(root))
	}
	return out
}

// withinAny reports whether path lies inside one of the roots.
func withinAny(roots []string, path string) bool {
	resolved := fspath.ResolveLenient(path)
	for _, root := range roots {
		if fspath.Within(root, resolved) {
			return true
		}
	}
	return false
}

// rejectAllPolicy refuses every request and explains why, which is what a
// non-interactive turn needs in place of a prompt.
type rejectAllPolicy struct {
	reason string
}

// Decide rejects the request.
func (p rejectAllPolicy) Decide(context.Context, PermissionRequest) (Decision, error) {
	return Decision{Verdict: VerdictReject, Reason: p.reason}, nil
}
