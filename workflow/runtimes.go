package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

// primaryRuntimeKey addresses the runtime the host was created with. Every
// other pool entry is keyed by the runtime key a RuntimeManager resolves for a
// model, so one run can hold one runtime per provider without the host
// knowing which backend speaks to it.
const primaryRuntimeKey = ""

// defaultRuntimeKey addresses the runtime a host starts when it has no model to
// resolve, such as the first session of a run that picks its model later. A
// manager reports the real runtime key through RuntimeHandle.Key and the pool
// re-files the entry under it, so the default runtime is never started twice.
const defaultRuntimeKey = "default"

// RuntimeHandle is one started runtime together with the resources the host
// must release once the run ends. Profile and Cleanup are optional: providers
// without an agent profile leave them nil. Key names the runtime the manager
// started when it knows it, which lets a runtime started on the host's behalf
// (a default runtime) be filed under the key later model lookups use.
type RuntimeHandle struct {
	Runtime *agent.Runtime
	Profile *agyagent.Profile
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
	Models(ctx context.Context) ([]ports.Model, error)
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
	profile *agyagent.Profile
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
	return defaultRuntimeKey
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

func (hr *hostRuntime) profileOf() *agyagent.Profile {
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
func (hr *hostRuntime) release() (*agent.Runtime, *agyagent.Profile, func()) {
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

func (h *Host) attach(rt *agent.Runtime, profile *agyagent.Profile) {
	if rt == nil {
		return
	}
	rt.SetPolicy(agent.NewChain(append([]agent.PermissionPolicy{&StagePolicy{host: h, profile: profile}}, h.opts.Policies...)...))
	rt.SetVirtualFS(h)
	rt.SetSteeringSource(h.takeSteering)
}

func (h *Host) subscribe(hr *hostRuntime, rt *agent.Runtime) {
	if rt == nil {
		return
	}
	sub := rt.Subscribe()
	hr.setSub(sub)
	if !h.spawn(func() {
		defer errs.Recover(func(err error) { h.emitError(h.SessionID(), err.Error()) })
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
	hr := h.ensureRuntime(defaultRuntimeKey, h.managerStart(defaultRuntimeKey))
	return h.startRuntime(ctx, hr, "")
}

// sessionRuntime is the runtime an initial session opens on. A host created with
// a manager resolves the model when it has one and starts the manager's default
// runtime when it does not, so opening the first session never depends on a
// runtime the host was constructed with.
func (h *Host) sessionRuntime(ctx context.Context, modelKey string) (*hostRuntime, error) {
	if h.opts.Runtimes != nil {
		return h.prepareRuntime(ctx, modelKey)
	}
	if hr := h.primaryRuntime(); hr != nil {
		return hr, nil
	}
	return nil, fmt.Errorf("%w: no runtime is configured for this run", ErrNoRuntime)
}

// prepareRuntime starts the runtime a model key needs, for the paths that then
// open a new session on it.
func (h *Host) prepareRuntime(ctx context.Context, modelKey string) (*hostRuntime, error) {
	hr, _, err := h.runtimeForModel(ctx, modelKey)
	return hr, err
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

func (h *Host) profileFor(sessionID string) *agyagent.Profile {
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
