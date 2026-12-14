package workflow

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

// poolDefaultKey is the placeholder runtime key the host asks for when it opens
// its first session before any model is known. The static manager serves it from
// its own fake backend so the placeholder start never counts as a model backend.
const poolDefaultKey = defaultRuntimeKey

// staticRuntimeManager is a RuntimeManager backed by one fake agent process per
// runtime key. It records how often each backend was started and cleaned up, so
// tests can prove runtimes start lazily on first use and are released exactly
// once when the run ends.
type staticRuntimeManager struct {
	mu      sync.Mutex
	hosts   map[string]*acptest.Host
	starts  map[string]int
	cleanup map[string]int
}

func newStaticRuntimeManager(t *testing.T, keys ...string) *staticRuntimeManager {
	t.Helper()
	mgr := &staticRuntimeManager{
		hosts:   make(map[string]*acptest.Host, len(keys)),
		starts:  make(map[string]int, len(keys)),
		cleanup: make(map[string]int, len(keys)),
	}
	for _, key := range keys {
		mgr.hosts[key] = acptest.NewHost()
	}
	return mgr
}

// Resolve maps a canonical <provider>/<id> model key to the runtime that serves
// it and the bare model id the transport expects.
func (m *staticRuntimeManager) Resolve(modelKey string) (string, string, error) {
	switch {
	case modelKey == "claude/default":
		return "acp:claude", "", nil
	case len(modelKey) > len("antigravity/") && modelKey[:len("antigravity/")] == "antigravity/":
		return "antigravity", modelKey[len("antigravity/"):], nil
	case len(modelKey) > len("zai/") && modelKey[:len("zai/")] == "zai/":
		return "api", modelKey, nil
	case len(modelKey) > len("claude/") && modelKey[:len("claude/")] == "claude/":
		return "acp:claude", modelKey[len("claude/"):], nil
	}
	return "", "", fmt.Errorf("static runtime manager: no runtime serves the model %q", modelKey)
}

// Start spawns the fake agent process for a runtime key and records the start.
// The cleanup it returns records the release, which is how the tests assert that
// every started backend is closed exactly once by Host.Close.
func (m *staticRuntimeManager) Start(ctx context.Context, runtimeKey, _ string) (RuntimeHandle, error) {
	key := runtimeKey
	if key == "" {
		key = poolDefaultKey
	}
	m.mu.Lock()
	host, ok := m.hosts[key]
	if ok {
		m.starts[key]++
	}
	m.mu.Unlock()
	if !ok {
		return RuntimeHandle{}, fmt.Errorf("static runtime manager: no backend for the runtime %q", key)
	}
	rt, err := agent.New(ctx, agent.Options{Starter: host.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	if err != nil {
		return RuntimeHandle{}, fmt.Errorf("static runtime manager: start %q: %w", key, err)
	}
	return RuntimeHandle{
		Runtime: rt,
		Key:     key,
		Cleanup: func() {
			m.mu.Lock()
			m.cleanup[key]++
			m.mu.Unlock()
		},
	}, nil
}

// Models returns no model table: these tests exercise runtime routing only.
func (m *staticRuntimeManager) Models(context.Context) ([]ports.Model, error) {
	return nil, nil
}

// Runnable accepts every model so the host never filters a key under test.
func (m *staticRuntimeManager) Runnable(context.Context) failover.Runnable {
	return nil
}

func (m *staticRuntimeManager) started(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts[key]
}

func (m *staticRuntimeManager) cleaned(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cleanup[key]
}

// newPoolHost builds a host that owns no runtime of its own and starts every
// backend through the manager.
func newPoolHost(t *testing.T, mgr *staticRuntimeManager) *Host {
	t.Helper()
	host, err := New(t.Context(), nil, Options{AgentDir: t.TempDir(), Cwd: t.TempDir(), Runtimes: mgr})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := host.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return host
}

// TestRuntimePoolStartsBackendsLazily proves one pool serves api, antigravity and
// acp models: no backend starts before a model needs it, each starts exactly once
// on first use, and every backend keeps its own wire model.
func TestRuntimePoolStartsBackendsLazily(t *testing.T) {
	backends := []string{"antigravity", "api", "acp:claude"}
	mgr := newStaticRuntimeManager(t, append([]string{poolDefaultKey}, backends...)...)
	host := newPoolHost(t, mgr)

	// The placeholder runtime opens the run's first session, before any model has
	// been chosen. No model backend may start that early.
	if got := mgr.started(poolDefaultKey); got != 1 {
		t.Fatalf("placeholder runtime started %d times, want 1", got)
	}
	for _, key := range backends {
		if got := mgr.started(key); got != 0 {
			t.Fatalf("%s backend started %d times before a model used it, want 0", key, got)
		}
	}

	cases := []struct {
		model string
		key   string
		wire  string
	}{
		{model: "antigravity/gemini-4-neon", key: "antigravity", wire: "gemini-4-neon"},
		{model: "zai/glm-5", key: "api", wire: "zai/glm-5"},
		{model: "claude/default", key: "acp:claude", wire: ""},
	}
	for _, tc := range cases {
		hr, wire, err := host.runtimeForModel(t.Context(), tc.model)
		if err != nil {
			t.Fatalf("%s: runtimeForModel: %v", tc.model, err)
		}
		if hr == nil || hr.runtime() == nil {
			t.Fatalf("%s: runtimeForModel returned no runtime", tc.model)
		}
		if wire != tc.wire {
			t.Fatalf("%s: wire model = %q, want %q", tc.model, wire, tc.wire)
		}
		if got := mgr.started(tc.key); got != 1 {
			t.Fatalf("%s: backend started %d times, want 1", tc.key, got)
		}
		for _, other := range backends {
			if other == tc.key {
				continue
			}
			// An earlier case may already have started this backend; what matters
			// is that using this model never starts another one.
			if got := mgr.started(other); got > 1 {
				t.Fatalf("%s: started %d times while %s was in use, want at most 1", other, got, tc.key)
			}
		}
	}

	// A second model on an already started acp backend reuses that runtime.
	_, wire, err := host.runtimeForModel(t.Context(), "claude/sonnet")
	if err != nil {
		t.Fatalf("claude/sonnet: runtimeForModel: %v", err)
	}
	if wire != "sonnet" {
		t.Fatalf("claude/sonnet: wire model = %q, want %q", wire, "sonnet")
	}
	if got := mgr.started("acp:claude"); got != 1 {
		t.Fatalf("acp:claude backend started %d times, want 1", got)
	}
}

// TestRuntimePoolCloseCleansUpEveryStartedRuntime proves the pool releases every
// backend a run started and never touches one it did not.
func TestRuntimePoolCloseCleansUpEveryStartedRuntime(t *testing.T) {
	backends := []string{"antigravity", "api", "acp:claude"}
	mgr := newStaticRuntimeManager(t, append([]string{poolDefaultKey}, backends...)...)
	host := newPoolHost(t, mgr)

	for _, model := range []string{"antigravity/gemini-4-neon", "zai/glm-5"} {
		if _, _, err := host.runtimeForModel(t.Context(), model); err != nil {
			t.Fatalf("%s: runtimeForModel: %v", model, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	want := map[string]int{
		poolDefaultKey: 1,
		"antigravity":  1,
		"api":          1,
		"acp:claude":   0,
	}
	for key, wantCleanups := range want {
		if got := mgr.cleaned(key); got != wantCleanups {
			t.Fatalf("%s: cleanup ran %d times, want %d", key, got, wantCleanups)
		}
	}
}
