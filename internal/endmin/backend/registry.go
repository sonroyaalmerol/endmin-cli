package backend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

// Deps is everything every backend in a registry may need. One struct covers
// all three transports so a caller builds a registry once per run instead of
// wiring each backend separately.
type Deps struct {
	// Config is the model configuration the run resolved. It drives the
	// provider list, model declarations, exclusions and per-model limits.
	Config modelconfig.Config
	// Policy decides which providers may be used at all. It is applied here and
	// again by every backend, so no code path can bypass it.
	Policy Policy
	// AgentDir is where per-run agent state and API key files live.
	AgentDir string
	// Secrets resolves API keys beyond environment and files. It may be nil.
	Secrets llm.SecretSource
	// Doer performs HTTP requests for API providers. It may be nil, in which
	// case the default client is used.
	Doer llm.Doer
	// AgyPath overrides the agy executable for antigravity providers.
	AgyPath string
	// Runner executes subprocesses for agy catalogs and agy workers.
	Runner CommandRunner
	// Starter overrides ACP process creation. It is a test seam: production
	// callers leave it nil and real agent binaries are spawned.
	Starter acp.Starter
	// Logger receives warnings about individual backend failures. It may be nil.
	Logger *slog.Logger
	// LookPath answers whether a backend's executable exists. It defaults to
	// exec.LookPath and exists so tests need not install agent binaries.
	LookPath func(string) (string, error)
	// AgyCatalog replaces agy model discovery for antigravity providers. It
	// receives the context of the listing call.
	AgyCatalog func(context.Context) ([]ports.Model, error)
	// APICatalog replaces model discovery for API providers. It receives the
	// provider name and its merged definition.
	APICatalog func(context.Context, string, modelconfig.Provider) ([]ports.Model, error)
}

// Registry is the run's provider table: the one place that knows which
// providers exist, which of them the policy allows, and how to reach their
// backends. Callers resolve a model key here and then talk to the backend
// without ever asking which transport it speaks. A registry is immutable once
// built, so it is safe to resolve and list from several worker goroutines.
type Registry struct {
	cfg    modelconfig.Config
	policy Policy
	logger *slog.Logger

	// byName and ordered are built once by NewRegistry and never mutated, so
	// lookups need no locking.
	byName  map[string]Backend
	ordered []Backend
}

// NewRegistry builds a backend for every provider the configuration knows
// about, including the built-in ones nobody configured explicitly. Providers of
// an unknown transport kind are skipped rather than guessed, because a typo in
// a kind must not silently become an HTTP provider.
func NewRegistry(deps Deps) *Registry {
	r := &Registry{
		cfg:    deps.Config,
		policy: deps.Policy,
		logger: deps.Logger,
		byName: make(map[string]Backend),
	}
	lookPath := deps.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	names := providerNames(deps.Config)
	backends := make([]Backend, 0, len(names))
	for _, name := range names {
		provider, ok := modelconfig.LookupProvider(deps.Config.Providers, name)
		if !ok {
			continue
		}
		var b Backend
		switch provider.TransportKind() {
		case modelconfig.ProviderKindAPI:
			b = newAPIBackend(name, provider, deps.Config, deps.Policy, deps.AgentDir, deps.Secrets, deps.Doer, deps.APICatalog)
		case modelconfig.ProviderKindAntigravity:
			agy := newAntigravityBackend(name, provider, deps.Config, deps.Policy, deps.AgyPath, deps.Runner)
			agy.lookPath = lookPath
			agy.catalogFunc = deps.AgyCatalog
			b = agy
		case modelconfig.ProviderKindACP:
			acpBackend := newACPBackend(name, provider, deps.Config, deps.Policy, deps.Starter)
			acpBackend.lookPath = lookPath
			acpBackend.logger = deps.Logger
			b = acpBackend
		default:
			continue
		}
		r.byName[name] = b
		backends = append(backends, b)
	}
	slices.SortFunc(backends, func(a, b Backend) int { return strings.Compare(a.Name(), b.Name()) })
	r.ordered = backends
	return r
}

// providerNames is the sorted union of the built-in provider names and the
// providers the configuration declares, so a config that only overrides one
// field still yields a backend for every built-in provider.
func providerNames(cfg modelconfig.Config) []string {
	builtin := modelconfig.BuiltinProviders()
	names := make([]string, 0, len(builtin)+len(cfg.Providers))
	seen := make(map[string]bool, len(builtin)+len(cfg.Providers))
	for name := range builtin {
		if trimmed := strings.TrimSpace(name); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			names = append(names, trimmed)
		}
	}
	for name := range cfg.Providers {
		if trimmed := strings.TrimSpace(name); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			names = append(names, trimmed)
		}
	}
	slices.Sort(names)
	return names
}

// Policy is the run policy every backend was built with. Callers consult it for
// messages and for deciding what to offer, never to branch on a transport.
func (r *Registry) Policy() Policy {
	if r == nil {
		return Policy{}
	}
	return r.policy
}

// Config is the model configuration every backend was built with.
func (r *Registry) Config() modelconfig.Config {
	if r == nil {
		return modelconfig.Config{}
	}
	return r.cfg
}

// Backend returns the backend serving a provider, reporting false when the
// provider is unknown.
func (r *Registry) Backend(provider string) (Backend, bool) {
	if r == nil {
		return nil, false
	}
	b, ok := r.byName[strings.TrimSpace(provider)]
	return b, ok
}

// Backends returns every backend in the run, sorted by provider name so listings
// and diagnostics are stable.
func (r *Registry) Backends() []Backend {
	if r == nil {
		return nil
	}
	return slices.Clone(r.ordered)
}

// Resolve maps a model key to the backend that serves it and its canonical
// provider/id parts. Bare ids are addressed the way a user means them, as
// Antigravity models, so a caller never has to guess the provider.
func (r *Registry) Resolve(modelKey string) (Backend, ports.ModelRef, error) {
	key := modelconfig.NormalizeModelKey(modelKey)
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return nil, ports.ModelRef{}, fmt.Errorf("backend: %q is not a model: expected provider/id with both parts non-empty", modelKey)
	}
	b, known := r.Backend(provider)
	if !known {
		return nil, ports.ModelRef{}, fmt.Errorf("backend: unknown model provider %q in %q", provider, modelKey)
	}
	if ok, why := r.policy.IsAllowed(provider, b.Kind()); !ok {
		return nil, ports.ModelRef{}, fmt.Errorf("backend: cannot use %s: %s", key, why)
	}
	return b, ports.ModelRef{Provider: provider, ID: id}, nil
}

// Models lists every model the run may use, asking all allowed backends at once
// so one slow agent cannot serialize the catalog. Individual failures are logged
// and skipped: a run with one broken provider still sees the others. The result
// is deduplicated by model key and sorted so callers get a stable list.
func (r *Registry) Models(ctx context.Context) ([]ports.Model, error) {
	if r == nil {
		return nil, nil
	}
	allowed := make([]Backend, 0, len(r.ordered))
	for _, b := range r.ordered {
		if ok, _ := r.policy.IsAllowed(b.Name(), b.Kind()); ok && !r.cfg.Excluded(b.Name()) {
			allowed = append(allowed, b)
		}
	}
	results := make([][]ports.Model, len(allowed))
	errs := make([]error, len(allowed))
	var wg sync.WaitGroup
	wg.Add(len(allowed))
	for i, b := range allowed {
		go func(i int, b Backend) {
			defer wg.Done()
			models, err := b.Models(ctx)
			if err != nil {
				errs[i] = err
				if r.logger != nil {
					r.logger.Warn("backend: listing models failed", "provider", b.Name(), "kind", b.Kind().String(), "error", err)
				}
				return
			}
			results[i] = models
		}(i, b)
	}
	wg.Wait()

	seen := make(map[string]bool)
	out := make([]ports.Model, 0, len(allowed))
	for _, models := range results {
		for _, model := range models {
			key := model.Key()
			if strings.TrimSpace(key) == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, model)
		}
	}
	if len(out) == 0 {
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		return nil, nil
	}
	slices.SortFunc(out, func(a, b ports.Model) int { return strings.Compare(a.Key(), b.Key()) })
	return out, nil
}

// Runnable returns a failover predicate for the whole run. Every model key is
// normalized, resolved and gated by the same policy, so failover walks across
// api, antigravity and acp models identically.
func (r *Registry) Runnable(ctx context.Context) failover.Runnable {
	if r == nil {
		return func(model string) (bool, string) {
			return false, "no model backends are configured"
		}
	}
	return func(model string) (bool, string) {
		key := modelconfig.NormalizeModelKey(model)
		if modelconfig.IsPattern(key) {
			return false, "model " + key + " is a pattern, not a model"
		}
		b, ref, err := r.Resolve(key)
		if err != nil {
			return false, err.Error()
		}
		if r.cfg.Excluded(ref.Provider) {
			return false, "provider " + ref.Provider + " is excluded"
		}
		return b.Runnable(ctx, ref.ID)
	}
}
