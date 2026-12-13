package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

type runtimeKind int

const (
	kindAgy runtimeKind = iota
	kindAPI
)

func driverKind(driver string) runtimeKind {
	if driver == DriverAPI {
		return kindAPI
	}
	return kindAgy
}

func (k runtimeKind) String() string {
	if k == kindAPI {
		return DriverAPI
	}
	return DriverAgy
}

type CompanionRuntime struct {
	Driver       string
	ProviderName string
	Start        func(context.Context) (*agent.Runtime, *agyagent.Profile, error)
}

type hostRuntime struct {
	driver string
	start  func(context.Context) (*agent.Runtime, *agyagent.Profile, error)

	mu      sync.Mutex
	once    sync.Once
	rt      *agent.Runtime
	profile *agyagent.Profile
	sub     *agent.Subscription
	err     error
}

func (hr *hostRuntime) kind() runtimeKind {
	return driverKind(hr.driver)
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

func (hr *hostRuntime) newSession(ctx context.Context, options agent.SessionOptions) (*agent.Session, error) {
	rt := hr.runtime()
	if rt == nil {
		return nil, fmt.Errorf("%w: the %s driver is not ready", ErrNoRuntime, hr.driver)
	}
	return rt.NewSession(ctx, options)
}

func (h *Host) attach(rt *agent.Runtime, profile *agyagent.Profile) {
	rt.SetPolicy(agent.NewChain(append([]agent.PermissionPolicy{&StagePolicy{host: h, profile: profile}}, h.opts.Policies...)...))
	rt.SetVirtualFS(h)
}

func (h *Host) subscribe(hr *hostRuntime, rt *agent.Runtime) {
	sub := rt.Subscribe()
	hr.setSub(sub)
	if !h.spawn(func() {
		defer errs.Recover(func(err error) { h.emitError(h.SessionID(), err.Error()) })
		h.watch(sub)
	}) {
		sub.Unsubscribe()
	}
}

func (h *Host) hasKind(k runtimeKind) bool {
	for _, hr := range h.runtimes {
		if hr.kind() == k {
			return true
		}
	}
	return false
}

func (h *Host) kindOf(model string) runtimeKind {
	if !strings.Contains(model, "/") && h.hasKind(kindAgy) {
		return kindAgy
	}
	if h.hasKind(kindAPI) {
		return kindAPI
	}
	return h.runtimes[0].kind()
}

func (h *Host) runtimeFor(ctx context.Context, k runtimeKind) (*hostRuntime, error) {
	primary := h.runtimes[0]
	if primary.kind() == k {
		return primary, nil
	}
	for _, hr := range h.runtimes[1:] {
		if hr.kind() == k {
			return h.startCompanion(ctx, hr)
		}
	}
	return nil, fmt.Errorf("%w: no %s runtime is configured for this run", ErrNoRuntime, k)
}

func (h *Host) startCompanion(ctx context.Context, hr *hostRuntime) (*hostRuntime, error) {
	hr.once.Do(func() {
		if hr.start == nil {
			hr.mu.Lock()
			hr.err = fmt.Errorf("%w: no %s runtime is configured for this run", ErrNoRuntime, hr.kind())
			hr.mu.Unlock()
			return
		}
		rt, profile, err := hr.start(ctx)
		if err != nil {
			hr.mu.Lock()
			hr.err = fmt.Errorf("the %s driver could not start: %w", hr.driver, err)
			hr.mu.Unlock()
			return
		}
		if rt == nil {
			hr.mu.Lock()
			hr.err = fmt.Errorf("the %s driver returned no runtime", hr.driver)
			hr.mu.Unlock()
			return
		}
		hr.mu.Lock()
		hr.rt = rt
		hr.profile = profile
		hr.mu.Unlock()
		h.attach(rt, profile)
		h.subscribe(hr, rt)
	})
	hr.mu.Lock()
	defer hr.mu.Unlock()
	if hr.err != nil {
		return nil, hr.err
	}
	return hr, nil
}

func (h *Host) activeRuntime() *hostRuntime {
	if hr := h.sess.runtimeOf(); hr != nil && hr.runtime() != nil {
		return hr
	}
	return h.runtimes[0]
}

func (h *Host) ActiveRuntime() *agent.Runtime {
	return h.activeRuntime().runtime()
}

func (h *Host) OtherRuntime() *agent.Runtime {
	active := h.ActiveRuntime()
	for _, hr := range h.runtimes {
		rt := hr.runtime()
		if rt != nil && rt != active {
			return rt
		}
	}
	return nil
}

func (h *Host) normalizeModel(id string) (string, bool) {
	key := strings.TrimSpace(id)
	if key == "" {
		return "", false
	}
	if modelconfig.IsAntigravity(key) {
		if h.hasKind(kindAgy) {
			return modelconfig.AntigravityID(key), true
		}
		return key, true
	}
	if !strings.Contains(key, "/") {
		if h.hasKind(kindAgy) || h.hasKind(kindAPI) {
			return key, true
		}
		return "", false
	}
	if h.hasKind(kindAPI) {
		return key, true
	}
	return "", false
}

func (h *Host) profileFor(sessionID string) *agyagent.Profile {
	for _, hr := range h.runtimes {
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
