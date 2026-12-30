// Package agent runs the models a session talks to. It treats every model
// source as the same thing: a provider of
// models that can list what it offers, say whether a model is runnable, build a
// runtime for it and run a worker on it. Antigravity, plain HTTP APIs and ACP
// subprocess agents differ only in how those four questions are answered, so
// callers never need to branch on the transport again.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Kind is the transport a provider uses to answer model questions.
type BackendKind string

const (
	// KindAPI is an HTTP model API spoken directly through llm.Client.
	KindAPI BackendKind = spec.ProviderKindAPI
	// KindAntigravity is the agy subprocess agent.
	KindAntigravity BackendKind = spec.ProviderKindAntigravity
	// KindACP is any agent speaking the Agent Client Protocol over stdio.
	KindACP BackendKind = spec.ProviderKindACP
)

// String returns the wire name of the kind.
func (k BackendKind) String() string { return string(k) }

// Valid reports whether the kind names a transport this package implements.
func (k BackendKind) Valid() bool {
	switch k {
	case KindAPI, KindAntigravity, KindACP:
		return true
	}
	return false
}

// Policy is the single place that decides which providers a run may use. It is
// enforced uniformly by the registry for catalog listing, runnability checks,
// runtime preparation and worker execution, so a disabled backend cannot leak
// models or spawn processes through any other path.
type BackendPolicy struct {
	// DisableAntigravity hides and refuses every antigravity provider.
	DisableAntigravity bool
	// DisableACP hides and refuses every acp provider, including ephemeral
	// providers registered from the CLI.
	DisableACP bool
	// AllowedProviders, when non-empty, is an allowlist of provider names. A
	// provider absent from the map is refused.
	AllowedProviders map[string]bool
}

// IsAllowed reports whether provider of the given kind may be used. When it may
// not, the returned reason explains why in one sentence suitable for a warning.
func (p BackendPolicy) IsAllowed(provider string, kind BackendKind) (bool, string) {
	switch {
	case !kind.Valid():
		return false, "unknown backend kind " + kind.String()
	case kind == KindAntigravity && p.DisableAntigravity:
		return false, "the antigravity backend is disabled"
	case kind == KindACP && p.DisableACP:
		return false, "the acp backend is disabled"
	case len(p.AllowedProviders) > 0 && !p.AllowedProviders[provider]:
		return false, "provider " + provider + " is not allowed"
	}
	return true, ""
}

// allows is IsAllowed for a backend of cfg, which may exclude it too. Every
// method of a backend asks it, so one that is off cannot list, run, prepare a
// runtime or execute a worker.
func (p BackendPolicy) allows(cfg spec.ModelConfig, provider string, kind BackendKind) (bool, string) {
	if ok, why := p.IsAllowed(provider, kind); !ok {
		return false, why
	}
	if cfg.Excluded(provider) {
		return false, "provider " + provider + " is excluded"
	}
	return true, ""
}

// CommandRunner runs one command and returns its captured output. It is
// deliberately narrower than worker.Runner and agycatalog.CommandRunner so
// either can adapt to it without this package importing them, which would
// create an import cycle once worker depends on backend.
type BackendCommandRunner interface {
	Run(ctx context.Context, name string, args []string, cwd string, stdin string) (stdout string, stderr string, err error)
}

// RuntimeEnv is everything a backend may need from the run that is preparing a
// runtime: where the run lives, what it may spawn and which model config the
// caller resolved.
type RuntimeEnv struct {
	RunID    string
	AgentDir string
	Home     string
	Cwd      string
	AddDirs  []string
	Env      []string
	Account  string
	// AgentSpec is the agent definition the antigravity backend installs for
	// this run. It lives here so the backend needs no reference to the workflow
	// package that renders it, keeping the import graph acyclic.
	AgentSpec   AgyAgentSpec
	ModelConfig func() (spec.ModelConfig, error)
	Secrets     llm.SecretSource
	Doer        llm.Doer
	Runner      BackendCommandRunner
	// ProviderName, when set, overrides the user-facing runtime label.
	ProviderName string
	AgyAvailable bool
	Logger       *slog.Logger
	// Metrics receives records of model, tool, compaction and cache events;
	// nil discards them.
	Metrics metrics.Recorder
}

// RuntimeSpec is the transport-neutral description of the process to start for
// a model. One shape covers agy, api and acp so workflow can key runtimes by
// RuntimeKey without knowing which backend produced them.
type RuntimeSpec struct {
	Key           string
	Path          string
	Args          []string
	RawArgs       bool
	Env           []string
	Starter       acp.Starter
	Agent         string
	GeminiDir     string
	LogFile       string
	ExpectVersion string
	ProviderName  string
	// Cleanup releases backend-owned resources (for example an agy profile)
	// once the runtime is closed. It may be nil.
	Cleanup func()
}

// WorkerRequest is one unattended worker turn on a model. Backends translate it
// into their own transport: an llm.Client completion for api, an agy
// subprocess for antigravity and a scoped ACP session for acp.
type WorkerRequest struct {
	Model   string
	Prompt  string
	RunID   string
	Cwd     string
	AddDirs []string
	Env     []string
	Stdin   string
	Timeout time.Duration
	// ReadOnly asks an agent backend to grant read-only tool access, which is
	// what scout and discover workers need.
	ReadOnly bool
	Policy   PermissionPolicy
	// Effort is how hard the model thinks, where the agent has a setting for
	// it; empty leaves it.
	Effort string
	// Gate is what the prompt passes on its way to the worker's model.
	Gate *modelio.Gate
}

// WorkerResult is the transport-neutral outcome of a worker turn.
type WorkerResult struct {
	Model     string
	Text      string
	Stdout    string
	Stderr    string
	Code      int
	Killed    bool
	Truncated bool
}

// Backend is one model source. Every implementation answers the same four
// questions, so callers treat antigravity, api and acp identically.
type Backend interface {
	// Name is the provider name used as the first half of a model key.
	Name() string
	// Kind is the transport this backend speaks.
	Kind() BackendKind
	// RuntimeKey identifies the runtime instance this backend needs. Models
	// sharing a runtime key share one subprocess or client session.
	RuntimeKey() string
	// WireModel converts a model id into whatever the transport expects. It
	// returns "" when the transport selects a model itself.
	WireModel(id string) string
	// Models lists the models this backend offers.
	Models(ctx context.Context) ([]spec.Model, error)
	// Runnable reports whether the model can run now, and why not when it
	// cannot.
	Runnable(ctx context.Context, modelID string) (bool, string)
	// PrepareRuntime describes the process to start for this backend.
	PrepareRuntime(ctx context.Context, env RuntimeEnv) (RuntimeSpec, error)
	// ExecuteWorker runs one unattended worker turn on the model.
	ExecuteWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error)
}

// Deps is everything every backend in a registry may need. One struct covers
// all three transports so a caller builds a registry once per run instead of
// wiring each backend separately.
type BackendDeps struct {
	// Config is the model configuration the run resolved. It drives the
	// provider list, model declarations, exclusions and per-model limits.
	Config spec.ModelConfig
	// Policy decides which providers may be used at all. It is applied here and
	// again by every backend, so no code path can bypass it.
	Policy BackendPolicy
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
	Runner BackendCommandRunner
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
	AgyCatalog func(context.Context) ([]spec.Model, error)
	// APICatalog replaces model discovery for API providers. It receives the
	// provider name and its merged definition.
	APICatalog func(context.Context, string, spec.Provider) ([]spec.Model, error)
	// Source, when set, is the model configuration as it is now. The registry
	// asks it on every use and rebuilds its backends when it changed, so a
	// provider added or changed in the settings is usable without a restart.
	// Config is then only the first configuration.
	Source func() (spec.ModelConfig, error)
}

// Registry is the run's provider table: the one place that knows which
// providers exist, which of them the policy allows, and how to reach their
// backends. Callers resolve a model key here and then talk to the backend
// without ever asking which transport it speaks. It is safe to resolve and list
// from several worker goroutines.
type BackendRegistry struct {
	deps   BackendDeps
	policy BackendPolicy
	logger *slog.Logger

	mu    sync.Mutex
	state atomic.Pointer[registryState]
}

// registryState is one build of the table. It is never changed once built: a
// changed configuration gets a new one.
type registryState struct {
	cfg     spec.ModelConfig
	byName  map[string]Backend
	ordered []Backend
}

// NewRegistry builds a backend for every provider the configuration knows
// about, including the built-in ones nobody configured explicitly. Providers of
// unknown kinds are skipped.
func NewBackendRegistry(deps BackendDeps) *BackendRegistry {
	r := &BackendRegistry{deps: deps, policy: deps.Policy, logger: deps.Logger}
	r.state.Store(buildRegistry(deps, deps.Config))
	return r
}

// current is the table for the configuration as it is now.
func (r *BackendRegistry) current() *registryState {
	st := r.state.Load()
	if r.deps.Source == nil {
		return st
	}
	cfg, err := r.deps.Source()
	if err != nil {
		if r.logger != nil {
			r.logger.Warn("backend: read the model config; keeping the last one", "error", err)
		}
		return st
	}
	if reflect.DeepEqual(cfg, st.cfg) {
		return st
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st = r.state.Load(); reflect.DeepEqual(cfg, st.cfg) {
		return st
	}
	st = buildRegistry(r.deps, cfg)
	r.state.Store(st)
	return st
}

func buildRegistry(deps BackendDeps, cfg spec.ModelConfig) *registryState {
	st := &registryState{cfg: cfg, byName: make(map[string]Backend)}
	lookPath := deps.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	names := providerNames(cfg)
	backends := make([]Backend, 0, len(names))
	for _, name := range names {
		provider, ok := spec.LookupProvider(cfg.Providers, name)
		if !ok {
			continue
		}
		var b Backend
		switch provider.TransportKind() {
		case spec.ProviderKindAPI:
			b = newAPIBackend(name, provider, cfg, deps.Policy, deps.AgentDir, deps.Secrets, deps.Doer, deps.APICatalog)
		case spec.ProviderKindAntigravity:
			agy := newAntigravityBackend(name, provider, cfg, deps.Policy, deps.AgentDir, deps.AgyPath, deps.Runner)
			if source, ok := deps.Secrets.(llm.AccountSource); ok {
				agy.accounts = source
			}
			agy.lookPath = lookPath
			agy.catalogFunc = deps.AgyCatalog
			b = agy
		case spec.ProviderKindACP:
			acpBackend := newACPBackend(name, provider, cfg, deps.Policy, deps.Starter)
			acpBackend.lookPath = lookPath
			acpBackend.logger = deps.Logger
			b = acpBackend
		default:
			continue
		}
		st.byName[name] = b
		backends = append(backends, b)
	}
	slices.SortFunc(backends, func(a, b Backend) int { return strings.Compare(a.Name(), b.Name()) })
	st.ordered = backends
	return st
}

// providerNames is the sorted union of the built-in provider names and the
// providers the configuration declares, so a config that only overrides one
// field still yields a backend for every built-in provider.
func providerNames(cfg spec.ModelConfig) []string {
	builtin := spec.BuiltinProviders()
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
func (r *BackendRegistry) Policy() BackendPolicy {
	if r == nil {
		return BackendPolicy{}
	}
	return r.policy
}

// Config is the model configuration every backend was built with.
func (r *BackendRegistry) Config() spec.ModelConfig {
	if r == nil {
		return spec.ModelConfig{}
	}
	return r.current().cfg
}

// Backend returns the backend serving a provider, reporting false when the
// provider is unknown.
func (r *BackendRegistry) Backend(provider string) (Backend, bool) {
	if r == nil {
		return nil, false
	}
	b, ok := r.current().byName[strings.TrimSpace(provider)]
	return b, ok
}

// Backends returns every backend in the run, sorted by provider name so listings
// and diagnostics are stable.
func (r *BackendRegistry) Backends() []Backend {
	if r == nil {
		return nil
	}
	return slices.Clone(r.current().ordered)
}

// Resolve maps a model key to the backend that serves it and its canonical
// provider/id parts. Bare ids are addressed the way a user means them, as
// Antigravity models, so a caller never has to guess the provider.
func (r *BackendRegistry) Resolve(modelKey string) (Backend, spec.ModelRef, error) {
	key := spec.NormalizeModelKey(modelKey)
	provider, id, ok := strings.Cut(key, "/")
	if !ok || provider == "" || id == "" {
		return nil, spec.ModelRef{}, fmt.Errorf("backend: %q is not a model: expected provider/id with both parts non-empty", modelKey)
	}
	b, known := r.Backend(provider)
	if !known {
		return nil, spec.ModelRef{}, fmt.Errorf("backend: unknown model provider %q in %q", provider, modelKey)
	}
	if ok, why := r.policy.IsAllowed(provider, b.Kind()); !ok {
		return nil, spec.ModelRef{}, fmt.Errorf("backend: cannot use %s: %s", key, why)
	}
	return b, spec.ModelRef{Provider: provider, ID: id}, nil
}

// Models lists every model the run may use, asking all allowed backends at once
// so one slow agent cannot serialize the catalog. Individual failures are logged
// and skipped: a run with one broken provider still sees the others. The result
// is deduplicated by model key and sorted so callers get a stable list.
func (r *BackendRegistry) Models(ctx context.Context) ([]spec.Model, error) {
	if r == nil {
		return nil, nil
	}
	st := r.current()
	allowed := make([]Backend, 0, len(st.ordered))
	for _, b := range st.ordered {
		if ok, _ := r.policy.IsAllowed(b.Name(), b.Kind()); ok && !st.cfg.Excluded(b.Name()) {
			allowed = append(allowed, b)
		}
	}
	results := make([][]spec.Model, len(allowed))
	errs := make([]error, len(allowed))
	var wg sync.WaitGroup
	wg.Add(len(allowed))
	for i, b := range allowed {
		go func(i int, b Backend) {
			defer wg.Done()
			models, err := b.Models(ctx)
			if err != nil {
				errs[i] = err
				if r.logger != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
					r.logger.Warn("backend: listing models failed", "provider", b.Name(), "kind", b.Kind().String(), "error", err)
				}
				return
			}
			results[i] = models
		}(i, b)
	}
	wg.Wait()

	seen := make(map[string]bool)
	out := make([]spec.Model, 0, len(allowed))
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
	slices.SortFunc(out, func(a, b spec.Model) int { return strings.Compare(a.Key(), b.Key()) })
	return out, nil
}

// Runnable returns a failover predicate for the whole run. Every model key is
// normalized, resolved and gated by the same policy, so failover walks across
// api, antigravity and acp models identically.
func (r *BackendRegistry) Runnable(ctx context.Context) failover.Runnable {
	if r == nil {
		return func(model string) (bool, string) {
			return false, "no model backends are configured"
		}
	}
	return func(model string) (bool, string) {
		key := spec.NormalizeModelKey(model)
		if spec.IsPattern(key) {
			return false, "model " + key + " is a pattern, not a model"
		}
		b, ref, err := r.Resolve(key)
		if err != nil {
			return false, err.Error()
		}
		if r.current().cfg.Excluded(ref.Provider) {
			return false, "provider " + ref.Provider + " is excluded"
		}
		return b.Runnable(ctx, ref.ID)
	}
}

type Verdict int

const (
	VerdictAllow Verdict = iota + 1
	VerdictReject
	VerdictDefer
)

type Decision struct {
	Verdict  Verdict
	OptionID string
	Reason   string
}

type PermissionRequest struct {
	SessionID string
	Request   acp.PermissionRequest
	Paths     []string
	Denied    []string
}

func (r PermissionRequest) Kind() string {
	return r.Request.ToolCall.Kind
}

func (r PermissionRequest) ToolCallID() string {
	return r.Request.ToolCall.ToolCallID
}

type PermissionPolicy interface {
	Decide(ctx context.Context, req PermissionRequest) (Decision, error)
}

type PolicyFunc func(ctx context.Context, req PermissionRequest) (Decision, error)

func (f PolicyFunc) Decide(ctx context.Context, req PermissionRequest) (Decision, error) {
	return f(ctx, req)
}

type Chain struct {
	policies []PermissionPolicy
}

func NewChain(policies ...PermissionPolicy) *Chain {
	return &Chain{policies: slices.Clone(policies)}
}

func (c *Chain) Decide(ctx context.Context, req PermissionRequest) (Decision, error) {
	for _, policy := range c.policies {
		if policy == nil {
			continue
		}
		decision, err := policy.Decide(ctx, req)
		if err != nil {
			return Decision{}, err
		}
		switch decision.Verdict {
		case VerdictDefer:
			continue
		case VerdictAllow, VerdictReject:
			return decision, nil
		default:
			return Decision{}, fmt.Errorf("%w %d", ErrInvalidVerdict, decision.Verdict)
		}
	}
	return Decision{Verdict: VerdictDefer}, nil
}

func selectOption(req PermissionRequest, decision Decision) (acp.PermissionOption, error) {
	if decision.OptionID != "" {
		option, ok := req.Request.Option(decision.OptionID)
		if !ok {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s", ErrInvalidOption, decision.OptionID)
		}
		if decision.Verdict == VerdictAllow && !acp.IsAllowKind(option.Kind) {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s is not an allow option", ErrInvalidOption, decision.OptionID)
		}
		if decision.Verdict == VerdictReject && !acp.IsRejectKind(option.Kind) {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s is not a reject option", ErrInvalidOption, decision.OptionID)
		}
		return option, nil
	}
	if decision.Verdict == VerdictAllow {
		for _, option := range req.Request.Options {
			if option.Kind == acp.PermissionAllowOnce {
				return option, nil
			}
		}
		return acp.PermissionOption{}, fmt.Errorf("%w: no allow_once option offered", ErrNoOption)
	}
	if option, ok := req.Request.RejectOption(); ok {
		return option, nil
	}
	return acp.PermissionOption{}, fmt.Errorf("%w: no reject option offered", ErrNoOption)
}

// SaferOptionID is the option this package adds to an agent's permission
// prompt: the agent hears its own refusal, and whoever runs it is to tell it
// to find a safer way.
const SaferOptionID = "endmin-safer-way"

// withSafer adds that option to a prompt that can be refused.
func withSafer(req acp.PermissionRequest) []acp.PermissionOption {
	if _, ok := req.RejectOption(); !ok {
		return req.Options
	}
	return append(slices.Clone(req.Options), acp.PermissionOption{OptionID: SaferOptionID, Name: risk.Safer, Kind: acp.PermissionRejectOnce})
}

type pendingPermission struct {
	id        string
	sessionID string
	options   []acp.PermissionOption
	ch        chan acp.PermissionOutcome
}

type permissionBroker struct {
	timeout func() time.Duration
	done    <-chan struct{}
	emit    func(Event)

	seq atomic.Uint64

	mu      sync.Mutex
	pending map[string]*pendingPermission
	closed  bool
}

func newPermissionBroker(timeout func() time.Duration, done <-chan struct{}, emit func(Event)) *permissionBroker {
	return &permissionBroker{
		timeout: timeout,
		done:    done,
		emit:    emit,
		pending: make(map[string]*pendingPermission),
	}
}

func (b *permissionBroker) nextID() uint64 {
	return b.seq.Add(1)
}

func (b *permissionBroker) requestID() string {
	return fmt.Sprintf("perm-%d", b.nextID())
}

func (b *permissionBroker) ask(ctx context.Context, requestID string, req PermissionRequest) (acp.PermissionOutcome, error) {
	pending := &pendingPermission{
		id:        requestID,
		sessionID: req.SessionID,
		options:   withSafer(req.Request),
		ch:        make(chan acp.PermissionOutcome, 1),
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return acp.Cancelled(), ErrClosed
	}
	b.pending[requestID] = pending
	b.mu.Unlock()
	b.emit(Event{
		Type:      EventPermissionRequest,
		SessionID: req.SessionID,
		Data: PermissionPrompt{
			RequestID: requestID,
			SessionID: req.SessionID,
			ToolCall:  req.Request.ToolCall,
			Options:   pending.options,
		},
	})
	timer := time.NewTimer(b.timeout())
	defer timer.Stop()
	select {
	case outcome := <-pending.ch:
		if option, ok := req.Request.RejectOption(); ok && outcome.OptionID == SaferOptionID {
			outcome = acp.Selected(option.OptionID)
		}
		return outcome, nil
	case <-timer.C:
		b.forget(requestID)
		option, ok := req.Request.RejectOption()
		if !ok {
			b.resolve(pending, acp.Cancelled())
			return acp.Cancelled(), nil
		}
		outcome := acp.Selected(option.OptionID)
		b.resolve(pending, outcome)
		return outcome, nil
	case <-ctx.Done():
		b.forget(requestID)
		return acp.Cancelled(), ctx.Err()
	case <-b.done:
		b.forget(requestID)
		return acp.Cancelled(), ErrClosed
	}
}

func (b *permissionBroker) respond(requestID, optionID string) error {
	b.mu.Lock()
	pending := b.pending[requestID]
	if pending == nil {
		b.mu.Unlock()
		return fmt.Errorf("%w: permission request %s", ErrNotFound, requestID)
	}
	if optionID != "" {
		if _, ok := acp.FindOption(pending.options, optionID); !ok {
			b.mu.Unlock()
			return fmt.Errorf("%w: %s", ErrInvalidOption, optionID)
		}
	}
	delete(b.pending, requestID)
	b.mu.Unlock()
	outcome := acp.Cancelled()
	if optionID != "" {
		outcome = acp.Selected(optionID)
	}
	b.resolve(pending, outcome)
	return nil
}

func (b *permissionBroker) forget(requestID string) {
	b.mu.Lock()
	delete(b.pending, requestID)
	b.mu.Unlock()
}

func (b *permissionBroker) resolveSession(sessionID string) {
	b.mu.Lock()
	var resolved []*pendingPermission
	for id, pending := range b.pending {
		if pending.sessionID != sessionID {
			continue
		}
		delete(b.pending, id)
		resolved = append(resolved, pending)
	}
	b.mu.Unlock()
	for _, pending := range resolved {
		b.resolve(pending, acp.Cancelled())
	}
}

func (b *permissionBroker) resolve(pending *pendingPermission, outcome acp.PermissionOutcome) {
	resolution := PermissionResolved{
		RequestID: pending.id,
		SessionID: pending.sessionID,
		OptionID:  outcome.OptionID,
		Cancelled: outcome.OptionID == "",
	}
	if option, ok := acp.FindOption(pending.options, outcome.OptionID); ok {
		resolution.Kind = option.Kind
	}
	b.emit(Event{Type: EventPermissionResolved, SessionID: pending.sessionID, Data: resolution})
	select {
	case pending.ch <- outcome:
	default:
	}
}

func (b *permissionBroker) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	pending := b.pending
	b.pending = make(map[string]*pendingPermission)
	b.mu.Unlock()
	for _, waiter := range pending {
		b.resolve(waiter, acp.Cancelled())
	}
}

type Subscription = pubsub.Subscription[Event]

type EventType string

const (
	EventTurnStart EventType = "turn_start"
	// EventPromptSent is what a session was sent, as the model read it.
	EventPromptSent         EventType = "prompt_sent"
	EventTurnEnd            EventType = "turn_end"
	EventMessageChunk       EventType = "message_chunk"
	EventThoughtChunk       EventType = "thought_chunk"
	EventToolCall           EventType = "tool_call"
	EventToolCallUpdate     EventType = "tool_call_update"
	EventPlan               EventType = "plan"
	EventModeUpdate         EventType = "mode_update"
	EventUsage              EventType = "usage"
	EventPermissionRequest  EventType = "permission_request"
	EventPermissionResolved EventType = "permission_resolved"
	EventError              EventType = "error"
	EventSessionUpdate      EventType = "session_update"
	EventCompaction         EventType = "compaction"
)

type Event struct {
	Type      EventType `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}

type TurnStart struct {
	Cwd   string `json:"cwd,omitempty"`
	Mode  string `json:"mode,omitempty"`
	Model string `json:"model,omitempty"`
}

// PromptSent is the text of a prompt and how many images went with it.
type PromptSent struct {
	Text   string `json:"text"`
	Images int    `json:"images,omitempty"`
}

type TurnEnd struct {
	StopReason   acp.StopReason `json:"stopReason"`
	ErrorMessage string         `json:"errorMessage,omitempty"`
	// Usage is what the agent says the turn used, when it says so.
	Usage *acp.PromptUsage `json:"usage,omitempty"`
}

type TextChunk struct {
	Content acp.ContentBlock `json:"content"`
}

type ModeUpdate struct {
	ModeID string `json:"modeId"`
}

type ErrorData struct {
	Message string `json:"message"`
}

type SessionUpdateData struct {
	Kind   string          `json:"kind"`
	Update json.RawMessage `json:"update"`
}

type PermissionPrompt struct {
	RequestID string                 `json:"requestId"`
	SessionID string                 `json:"sessionId"`
	ToolCall  acp.ToolCallUpdate     `json:"toolCall"`
	Options   []acp.PermissionOption `json:"options"`
}

type PermissionResolved struct {
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	OptionID  string `json:"optionId,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Cancelled bool   `json:"cancelled"`
}
