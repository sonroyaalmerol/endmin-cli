package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// secretSource is a static llm.SecretSource keyed by the "provider/<name>"
// secret name the resolver asks for.
type secretSource map[string]string

func (s secretSource) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

type accountSecretSource struct {
	accounts map[string][]string
	keys     map[string]string
}

func (s *accountSecretSource) Secret(name string) (string, bool, error) {
	value, ok := s.keys[name]
	return value, ok, nil
}

func (s *accountSecretSource) Accounts(provider string) ([]string, error) {
	return slices.Clone(s.accounts[provider]), nil
}

func (s *accountSecretSource) APIKey(ctx context.Context, provider string) (string, error) {
	cred, err := s.Credential(ctx, provider, llm.AccountFor(ctx, provider))
	if err != nil {
		return "", err
	}
	return cred.Key, nil
}

func (s *accountSecretSource) Credential(_ context.Context, provider, account string) (llm.Credential, error) {
	slug := account
	if slug == "" {
		if names := s.accounts[provider]; len(names) > 0 {
			slug = names[0]
		}
	}
	value, ok := s.keys[provider+"/"+slug]
	if !ok {
		return llm.Credential{}, fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
	}
	return llm.Credential{Key: value, Account: slug}, nil
}

type accountDoer struct {
	mu       sync.Mutex
	statuses map[string]int
	auths    []string
}

func (d *accountDoer) Do(req *http.Request) (*http.Response, error) {
	if _, err := io.ReadAll(req.Body); err != nil {
		return nil, err
	}
	if err := req.Body.Close(); err != nil {
		return nil, err
	}
	auth := req.Header.Get("Authorization")
	d.mu.Lock()
	d.auths = append(d.auths, auth)
	status := d.statuses[auth]
	d.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	body := `{"choices":[{"message":{"role":"assistant","content":"account ok"},"finish_reason":"stop"}]}`
	if status != http.StatusOK {
		body = `{"error":{"message":"unauthorized"}}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (d *accountDoer) Auths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.auths)
}

// runnerCall records one fake subprocess invocation.
type runnerCall struct {
	Name  string
	Args  []string
	Cwd   string
	Stdin string
}

// runner is a fake backend.CommandRunner. It records every invocation and
// returns the canned output, which makes agy discovery and worker execution
// deterministic without an agy binary.
type runner struct {
	mu     sync.Mutex
	calls  []runnerCall
	stdout string
	stderr string
	err    error
}

func (r *runner) Run(_ context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, runnerCall{Name: name, Args: slices.Clone(args), Cwd: cwd, Stdin: stdin})
	r.mu.Unlock()
	return r.stdout, r.stderr, r.err
}

func (r *runner) Calls() []runnerCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// doer is a fake HTTP transport for API providers. It records the decoded
// request bodies so a test can assert which provider and model were asked for.
type doer struct {
	mu     sync.Mutex
	bodies []map[string]any
	reply  string
}

func (d *doer) Do(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if err := req.Body.Close(); err != nil {
		return nil, err
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.bodies = append(d.bodies, decoded)
	reply := d.reply
	d.mu.Unlock()
	if reply == "" {
		reply = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(reply)),
	}, nil
}

func (d *doer) Bodies() []map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.bodies)
}

// gate is a rendezvous that fails when callers do not arrive concurrently. It
// proves model listing asks every backend at once instead of walking them.
type gate struct {
	mu       sync.Mutex
	arrived  int
	expected int
	open     chan struct{}
	serial   atomic.Bool
}

func newGate(expected int) *gate {
	return &gate{expected: expected, open: make(chan struct{})}
}

func (g *gate) wait() {
	g.mu.Lock()
	g.arrived++
	if g.arrived >= g.expected {
		close(g.open)
	}
	g.mu.Unlock()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-g.open:
	case <-timer.C:
		g.serial.Store(true)
	}
}

// lookupFound answers exec.LookPath without needing the binary installed.
func lookupFound(string) (string, error) { return "/usr/local/bin/agent", nil }

// modelKeys renders model records as their canonical keys.
func modelKeys(models []specpkg.Model) []string {
	out := make([]string, 0, len(models))
	for _, model := range models {
		out = append(out, model.Key())
	}
	return out
}

func TestRegistryResolveAndWireModel(t *testing.T) {
	cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"acpagent": {Kind: specpkg.ProviderKindACP, Command: "agent-bin", Models: []string{"fast"}},
	}}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Config: cfg, LookPath: lookupFound})

	tests := []struct {
		name          string
		key           string
		wantBackend   string
		wantKind      agent.BackendKind
		wantProvider  string
		wantID        string
		wantRuntime   string
		wantWireModel string
		wantErr       string
	}{
		{
			name:        "api provider",
			key:         "openrouter/anthropic/claude",
			wantBackend: "openrouter", wantKind: agent.KindAPI,
			wantProvider: "openrouter", wantID: "anthropic/claude",
			wantRuntime: "api", wantWireModel: "openrouter/anthropic/claude",
		},
		{
			name:        "antigravity canonical",
			key:         "antigravity/gemini-3",
			wantBackend: "antigravity", wantKind: agent.KindAntigravity,
			wantProvider: "antigravity", wantID: "gemini-3",
			wantRuntime: "antigravity", wantWireModel: "gemini-3",
		},
		{
			name:        "antigravity bare id",
			key:         "gemini-3",
			wantBackend: "antigravity", wantKind: agent.KindAntigravity,
			wantProvider: "antigravity", wantID: "gemini-3",
			wantRuntime: "antigravity", wantWireModel: "gemini-3",
		},
		{
			name:        "acp default model",
			key:         "acpagent/default",
			wantBackend: "acpagent", wantKind: agent.KindACP,
			wantProvider: "acpagent", wantID: "default",
			wantRuntime: "acp:acpagent", wantWireModel: "",
		},
		{
			name:        "acp named model",
			key:         "acpagent/fast",
			wantBackend: "acpagent", wantKind: agent.KindACP,
			wantProvider: "acpagent", wantID: "fast",
			wantRuntime: "acp:acpagent", wantWireModel: "fast",
		},
		{name: "unknown provider", key: "nope/model", wantErr: "unknown model provider"},
		{name: "empty", key: "", wantErr: "is not a model"},
		{name: "blank", key: "   ", wantErr: "is not a model"},
		{name: "slash only", key: "/", wantErr: "is not a model"},
		{name: "empty id", key: "openrouter/", wantErr: "is not a model"},
		{name: "empty provider", key: "/gemini-3", wantErr: "is not a model"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, ref, err := registry.Resolve(tc.key)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Resolve(%q) err = %v, want %q", tc.key, err, tc.wantErr)
				}
				if b != nil {
					t.Fatalf("Resolve(%q) backend = %v, want nil on error", tc.key, b)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q) err = %v", tc.key, err)
			}
			if b.Name() != tc.wantBackend || b.Kind() != tc.wantKind {
				t.Fatalf("Resolve(%q) backend = %s/%s, want %s/%s", tc.key, b.Name(), b.Kind(), tc.wantBackend, tc.wantKind)
			}
			want := specpkg.ModelRef{Provider: tc.wantProvider, ID: tc.wantID}
			if ref != want {
				t.Fatalf("Resolve(%q) ref = %+v, want %+v", tc.key, ref, want)
			}
			if got := b.RuntimeKey(); got != tc.wantRuntime {
				t.Errorf("RuntimeKey() = %q, want %q", got, tc.wantRuntime)
			}
			if got := b.WireModel(ref.ID); got != tc.wantWireModel {
				t.Errorf("WireModel(%q) = %q, want %q", ref.ID, got, tc.wantWireModel)
			}
		})
	}

	// A bare id and its canonical form must address the same model, so callers
	// never need to know which provider a legacy key came from.
	_, bare, err := registry.Resolve("gemini-3")
	if err != nil {
		t.Fatalf("Resolve(bare) err = %v", err)
	}
	_, canonical, err := registry.Resolve("antigravity/gemini-3")
	if err != nil {
		t.Fatalf("Resolve(canonical) err = %v", err)
	}
	if bare != canonical {
		t.Fatalf("bare ref = %+v, canonical ref = %+v, want identical", bare, canonical)
	}
}

func TestPolicyGating(t *testing.T) {
	cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"acpagent": {Kind: specpkg.ProviderKindACP, Command: "agent-bin", Models: []string{"fast"}},
		"openai":   {Models: []string{"gpt-x"}},
	}}
	agyCatalog := func(context.Context) ([]specpkg.Model, error) {
		return []specpkg.Model{{ID: "agy-1"}}, nil
	}

	tests := []struct {
		name       string
		policy     agent.BackendPolicy
		wantModels []string
		refused    []string
		reason     string
	}{
		{
			name:       "disable antigravity",
			policy:     agent.BackendPolicy{DisableAntigravity: true},
			wantModels: []string{"acpagent/fast", "openai/gpt-x"},
			refused:    []string{"antigravity/agy-1", "agy-1"},
			reason:     "disabled",
		},
		{
			name:       "disable acp",
			policy:     agent.BackendPolicy{DisableACP: true},
			wantModels: []string{"antigravity/agy-1", "openai/gpt-x"},
			refused:    []string{"acpagent/fast", "acpagent/default"},
			reason:     "disabled",
		},
		{
			name:       "allowed providers",
			policy:     agent.BackendPolicy{AllowedProviders: map[string]bool{"openai": true}},
			wantModels: []string{"openai/gpt-x"},
			refused:    []string{"antigravity/agy-1", "acpagent/fast", "zai/glm-4"},
			reason:     "not allowed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			registry := agent.NewBackendRegistry(agent.BackendDeps{
				Config:     cfg,
				Policy:     tc.policy,
				Secrets:    secretSource{},
				LookPath:   lookupFound,
				Runner:     &runner{},
				AgyCatalog: agyCatalog,
			})
			ctx := context.Background()

			for _, key := range tc.refused {
				if _, _, err := registry.Resolve(key); err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Errorf("Resolve(%q) err = %v, want %q", key, err, tc.reason)
				}
				if ok, why := registry.Runnable(ctx)(key); ok || !strings.Contains(why, tc.reason) {
					t.Errorf("Runnable(%q) = %v, %q, want refused with %q", key, ok, why, tc.reason)
				}
			}
			models, err := registry.Models(ctx)
			if err != nil {
				t.Fatalf("Models err = %v", err)
			}
			if got := modelKeys(models); !slices.Equal(got, tc.wantModels) {
				t.Fatalf("Models = %v, want %v", got, tc.wantModels)
			}
			// The policy must gate runtime preparation and worker execution too,
			// not just the catalog, or a disabled backend could still spawn.
			for _, name := range []string{"antigravity", "acpagent", "zai"} {
				b, ok := registry.Backend(name)
				if !ok {
					t.Fatalf("Backend(%q) is missing", name)
				}
				allowed, _ := tc.policy.IsAllowed(b.Name(), b.Kind())
				_, runtimeErr := b.PrepareRuntime(ctx, agent.RuntimeEnv{})
				_, workerErr := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: name + "/x", Prompt: "hi"})
				if allowed {
					if runtimeErr != nil && strings.Contains(runtimeErr.Error(), "not allowed") {
						t.Errorf("%s PrepareRuntime refused an allowed backend: %v", name, runtimeErr)
					}
					continue
				}
				if runtimeErr == nil || !strings.Contains(runtimeErr.Error(), tc.reason) {
					t.Errorf("%s PrepareRuntime err = %v, want %q", name, runtimeErr, tc.reason)
				}
				if workerErr == nil || !strings.Contains(workerErr.Error(), tc.reason) {
					t.Errorf("%s ExecuteWorker err = %v, want %q", name, workerErr, tc.reason)
				}
			}
		})
	}
}

func TestRegistryModelsParallelAndRunnable(t *testing.T) {
	const parallelBackends = 2 // one api catalog and one agy catalog
	catalogs := newGate(parallelBackends)
	cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"zai":      {Models: []string{"glm-4"}},
		"acpagent": {Kind: specpkg.ProviderKindACP, Command: "agent-bin", Models: []string{"fast", "slow"}},
	}}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config: cfg,
		Secrets: secretSource{
			"provider/zai": "zai-key",
		},
		LookPath: lookupFound,
		APICatalog: func(_ context.Context, name string, _ specpkg.Provider) ([]specpkg.Model, error) {
			if name != "zai" {
				return nil, nil
			}
			catalogs.wait()
			return []specpkg.Model{{ID: "glm-4", Name: "GLM 4"}}, nil
		},
		AgyCatalog: func(context.Context) ([]specpkg.Model, error) {
			catalogs.wait()
			return []specpkg.Model{{ID: "agy-1", Name: "Agy 1"}, {ID: "agy-2", Name: "Agy 2"}}, nil
		},
	})
	ctx := context.Background()

	models, err := registry.Models(ctx)
	if err != nil {
		t.Fatalf("Models err = %v", err)
	}
	if catalogs.serial.Load() {
		t.Fatal("Models listed backends one after another, want parallel")
	}
	want := []string{"acpagent/fast", "acpagent/slow", "antigravity/agy-1", "antigravity/agy-2", "zai/glm-4"}
	if got := modelKeys(models); !slices.Equal(got, want) {
		t.Fatalf("Models = %v, want %v", got, want)
	}
	for _, model := range models {
		if model.Provider == "" || model.ID == "" {
			t.Fatalf("model %+v has an incomplete key", model)
		}
	}

	runnable := registry.Runnable(ctx)
	tests := []struct {
		model  string
		wantOK bool
		reason string
	}{
		{"zai/glm-4", true, ""},
		{"glm-4", true, ""}, // normalized to antigravity/glm-4, which only needs agy
		{"antigravity/agy-1", true, ""},
		{"acpagent/fast", true, ""},
		{"zai/*", false, "pattern"},
		{"unknown/model", false, "unknown model provider"},
	}
	for _, tc := range tests {
		ok, why := runnable(tc.model)
		if ok != tc.wantOK || (tc.reason != "" && !strings.Contains(why, tc.reason)) {
			t.Errorf("Runnable(%q) = %v, %q, want %v %q", tc.model, ok, why, tc.wantOK, tc.reason)
		}
	}

	// A backend whose executable cannot be found must report why, not panic.
	missing := agent.NewBackendRegistry(agent.BackendDeps{
		Config:   cfg,
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		AgyCatalog: func(context.Context) ([]specpkg.Model, error) {
			return nil, nil
		},
	})
	for _, key := range []string{"antigravity/agy-1", "acpagent/fast"} {
		ok, why := missing.Runnable(ctx)(key)
		if ok || !strings.Contains(why, "not installed") {
			t.Errorf("Runnable(%q) with a missing binary = %v, %q, want not installed", key, ok, why)
		}
	}
}

func failingModelsRegistry(logger *slog.Logger, err error) *agent.BackendRegistry {
	return agent.NewBackendRegistry(agent.BackendDeps{
		Policy:   agent.BackendPolicy{AllowedProviders: map[string]bool{"antigravity": true}},
		Logger:   logger,
		LookPath: lookupFound,
		AgyCatalog: func(context.Context) ([]specpkg.Model, error) {
			return nil, err
		},
	})
}

func TestRegistryModelsSuppressesWarningForCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var logs bytes.Buffer
	registry := failingModelsRegistry(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})), errors.New("agy offline"))
	if _, err := registry.Models(ctx); err == nil {
		t.Fatal("Models succeeded, want the backend error")
	}
	if logs.Len() != 0 {
		t.Fatalf("logs = %q, want no warning for a canceled context", logs.String())
	}
}

func TestRegistryModelsSuppressesWarningForCanceledBackendError(t *testing.T) {
	var logs bytes.Buffer
	registry := failingModelsRegistry(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})), context.Canceled)
	if _, err := registry.Models(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Models = %v, want context.Canceled", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("logs = %q, want no warning for a canceled backend", logs.String())
	}
}

func TestRegistryModelsLogsWarningForLiveFailure(t *testing.T) {
	var logs bytes.Buffer
	registry := failingModelsRegistry(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})), errors.New("agy offline"))
	if _, err := registry.Models(context.Background()); err == nil {
		t.Fatal("Models succeeded, want the backend error")
	}
	if !strings.Contains(logs.String(), "backend: listing models failed") {
		t.Fatalf("logs = %q, want the listing failure warning", logs.String())
	}
}

func TestPrepareRuntimeAndExecuteWorker(t *testing.T) {
	cfg := specpkg.ModelConfig{
		MaxTokens: map[string]int{"zai/model-x": 256},
		Providers: map[string]specpkg.Provider{
			"zai":      {Models: []string{"model-x"}},
			"acpagent": {Kind: specpkg.ProviderKindACP, Command: "agent-bin", Args: []string{"--acp"}, Env: []string{"AGENT_TOKEN=1"}, Models: []string{"fast"}},
		},
	}
	secrets := secretSource{"provider/zai": "zai-key"}
	agy := &runner{stdout: "worker said hi\n", stderr: "note"}
	httpDoer := &doer{reply: `{"choices":[{"message":{"role":"assistant","content":"api said hi"},"finish_reason":"stop"}]}`}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:   cfg,
		Secrets:  secrets,
		Doer:     httpDoer,
		Runner:   agy,
		LookPath: lookupFound,
	})
	ctx := context.Background()

	t.Run("prepare api runtime", func(t *testing.T) {
		b, ref, err := registry.Resolve("zai/model-x")
		if err != nil {
			t.Fatal(err)
		}
		spec, err := b.PrepareRuntime(ctx, agent.RuntimeEnv{})
		if err != nil {
			t.Fatalf("PrepareRuntime err = %v", err)
		}
		if spec.Key != "api" || spec.Path != "endmin-api" || spec.Starter == nil {
			t.Fatalf("api runtime spec = %+v, want the in-process starter", spec)
		}
		if ref.Provider != "zai" || ref.ID != "model-x" {
			t.Fatalf("ref = %+v", ref)
		}
		// The policy gate must come before any work.
		blocked := agent.NewBackendRegistry(agent.BackendDeps{Config: cfg, Policy: agent.BackendPolicy{AllowedProviders: map[string]bool{"antigravity": true}}})
		apiBackend, ok := blocked.Backend("zai")
		if !ok {
			t.Fatal("Backend(zai) is missing")
		}
		if _, err := apiBackend.PrepareRuntime(ctx, agent.RuntimeEnv{}); err == nil {
			t.Fatal("PrepareRuntime for a refused provider must fail")
		}
	})

	t.Run("prepare antigravity runtime", func(t *testing.T) {
		b, ok := registry.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		spec, err := b.PrepareRuntime(ctx, agent.RuntimeEnv{})
		if err != nil {
			t.Fatalf("PrepareRuntime err = %v", err)
		}
		if spec.Key != "antigravity" || spec.Path != "agy" || spec.ExpectVersion != agent.VerifiedAgyVersion {
			t.Fatalf("antigravity runtime spec = %+v", spec)
		}

		dir := t.TempDir()
		home := t.TempDir()
		tokenPath := agent.AgyAccountTokenPath(dir, "work")
		if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
			t.Fatalf("seed account token: %v", err)
		}
		if err := os.WriteFile(tokenPath, []byte(`{"token":{"access_token":"work"}}`), 0o600); err != nil {
			t.Fatalf("seed account token: %v", err)
		}
		spec, err = b.PrepareRuntime(ctx, agent.RuntimeEnv{
			RunID:     "run-1",
			AgentDir:  dir,
			Home:      home,
			Account:   "work",
			AgentSpec: agySpec(),
		})
		if err != nil {
			t.Fatalf("PrepareRuntime with a run err = %v", err)
		}
		if spec.Agent != "endmin" || spec.GeminiDir != filepath.Join(dir, "agy", "gemini") || spec.LogFile == "" || spec.Cleanup == nil {
			t.Fatalf("installed runtime spec = %+v, want the shared agy gemini dir", spec)
		}
		if err := os.WriteFile(spec.LogFile, []byte("log"), 0o600); err != nil {
			t.Fatalf("seed log file: %v", err)
		}
		spec.Cleanup()
		if _, err := os.Stat(spec.LogFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Cleanup left %s behind: %v", spec.LogFile, err)
		}
	})

	t.Run("prepare acp runtime", func(t *testing.T) {
		b, ok := registry.Backend("acpagent")
		if !ok {
			t.Fatal("Backend(acpagent) is missing")
		}
		spec, err := b.PrepareRuntime(ctx, agent.RuntimeEnv{})
		if err != nil {
			t.Fatalf("PrepareRuntime err = %v", err)
		}
		if spec.Key != "acp:acpagent" || spec.Path != "agent-bin" || !spec.RawArgs {
			t.Fatalf("acp runtime spec = %+v", spec)
		}
		if !slices.Equal(spec.Args, []string{"--acp"}) || !slices.Equal(spec.Env, []string{"AGENT_TOKEN=1"}) {
			t.Fatalf("acp runtime args/env = %v/%v", spec.Args, spec.Env)
		}
	})

	t.Run("execute antigravity worker", func(t *testing.T) {
		b, ok := registry.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		result, err := b.ExecuteWorker(ctx, agent.WorkerRequest{
			Model:  "antigravity/gemini-3",
			Prompt: "summarize",
			Cwd:    t.TempDir(),
			AddDirs: []string{
				"/tmp",
			},
			ReadOnly: true,
			Timeout:  time.Minute,
		})
		if err != nil {
			t.Fatalf("ExecuteWorker err = %v", err)
		}
		if result.Text != "worker said hi\n" || result.Stdout != "worker said hi\n" || result.Stderr != "note" || result.Model != "gemini-3" {
			t.Fatalf("worker result = %+v", result)
		}
		calls := agy.Calls()
		if len(calls) != 1 {
			t.Fatalf("runner calls = %v, want one", calls)
		}
		if calls[0].Name != "agy" {
			t.Errorf("runner name = %q, want agy", calls[0].Name)
		}
		args := strings.Join(calls[0].Args, " ")
		for _, want := range []string{"--model gemini-3", "--mode plan", "--sandbox", "--print summarize"} {
			if !strings.Contains(args, want) {
				t.Errorf("agy argv %q is missing %q", args, want)
			}
		}
		if strings.Contains(args, "--gemini-dir") {
			t.Errorf("agy argv %q must not pass --gemini-dir to print mode", args)
		}
	})

	t.Run("execute antigravity worker failure", func(t *testing.T) {
		failing := agent.NewBackendRegistry(agent.BackendDeps{
			Config:   cfg,
			LookPath: lookupFound,
			Runner:   &runner{stderr: "boom", err: errors.New("exit status 3")},
		})
		b, ok := failing.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		result, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "gemini-3", Prompt: "go"})
		if err == nil {
			t.Fatal("ExecuteWorker must report a failed subprocess")
		}
		if result.Stderr != "boom" {
			t.Fatalf("worker result = %+v, want the stderr", result)
		}
	})

	t.Run("execute api worker", func(t *testing.T) {
		b, ok := registry.Backend("zai")
		if !ok {
			t.Fatal("Backend(zai) is missing")
		}
		result, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "zai/model-x", Prompt: "hello"})
		if err != nil {
			t.Fatalf("ExecuteWorker err = %v", err)
		}
		if result.Text != "api said hi" || result.Model != "zai/model-x" {
			t.Fatalf("worker result = %+v", result)
		}
		bodies := httpDoer.Bodies()
		if len(bodies) != 1 {
			t.Fatalf("doer calls = %v, want one", bodies)
		}
		if got := bodies[0]["model"]; got != "model-x" {
			t.Errorf("wire model = %v, want model-x", got)
		}
		if _, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "openai/gpt-x", Prompt: "hello"}); err == nil {
			t.Fatal("an api backend must refuse another provider's model")
		}
		if _, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "zai/model-x"}); err == nil {
			t.Fatal("an empty worker prompt must be refused")
		}
	})

	t.Run("execute antigravity worker pinned account", func(t *testing.T) {
		dir := t.TempDir()
		tokenPath := agent.AgyAccountTokenPath(dir, "work")
		if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tokenPath, []byte(`{"token":{"access_token":"work"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pinned := agent.NewBackendRegistry(agent.BackendDeps{
			Config:   cfg,
			AgentDir: dir,
			LookPath: lookupFound,
			Runner:   agy,
		})
		b, ok := pinned.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		if _, err := b.ExecuteWorker(llm.WithAccount(ctx, "antigravity", "work"), agent.WorkerRequest{
			Model:  "antigravity/gemini-3",
			Prompt: "summarize",
		}); err != nil {
			t.Fatalf("ExecuteWorker err = %v", err)
		}
		link := filepath.Join(dir, "agy", "gemini", "antigravity-cli")
		current, err := os.Readlink(link)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
		if current != want {
			t.Fatalf("app data link = %q, want %q", current, want)
		}
		calls := agy.Calls()
		if last := calls[len(calls)-1]; slices.Contains(last.Args, "--gemini-dir") {
			t.Fatalf("agy argv %v must not pass --gemini-dir", last.Args)
		}
	})
}

func TestAPIWorkerWalksAccounts(t *testing.T) {
	cfg := specpkg.ModelConfig{
		MaxTokens: map[string]int{"zai/model-x": 256},
		Providers: map[string]specpkg.Provider{
			"zai": {Models: []string{"model-x"}},
		},
	}
	source := &accountSecretSource{
		accounts: map[string][]string{"zai": {"default", "work"}},
		keys: map[string]string{
			"zai/default": "key-default",
			"zai/work":    "key-work",
		},
	}
	httpDoer := &accountDoer{statuses: map[string]int{"Bearer key-default": http.StatusUnauthorized}}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:  cfg,
		Secrets: source,
		Doer:    httpDoer,
	})
	b, ok := registry.Backend("zai")
	if !ok {
		t.Fatal("Backend(zai) is missing")
	}
	result, err := b.ExecuteWorker(context.Background(), agent.WorkerRequest{Model: "zai/model-x", Prompt: "hello"})
	if err != nil {
		t.Fatalf("ExecuteWorker err = %v, want the second account to succeed", err)
	}
	if result.Text != "account ok" || result.Model != "zai/model-x" {
		t.Fatalf("worker result = %+v, want account ok from zai/model-x", result)
	}
	want := []string{"Bearer key-default", "Bearer key-work"}
	if got := httpDoer.Auths(); !slices.Equal(got, want) {
		t.Fatalf("auth headers = %v, want %v", got, want)
	}
}

func TestAPIWorkerPinnedAccountDoesNotWalk(t *testing.T) {
	cfg := specpkg.ModelConfig{
		MaxTokens: map[string]int{"zai/model-x": 256},
		Providers: map[string]specpkg.Provider{
			"zai": {Models: []string{"model-x"}},
		},
	}
	source := &accountSecretSource{
		accounts: map[string][]string{"zai": {"default", "work"}},
		keys: map[string]string{
			"zai/default": "key-default",
			"zai/work":    "key-work",
		},
	}
	httpDoer := &accountDoer{statuses: map[string]int{"Bearer key-work": http.StatusUnauthorized}}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:  cfg,
		Secrets: source,
		Doer:    httpDoer,
	})
	b, ok := registry.Backend("zai")
	if !ok {
		t.Fatal("Backend(zai) is missing")
	}
	ctx := llm.WithAccount(context.Background(), "zai", "work")
	if _, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "zai/model-x", Prompt: "hello"}); err == nil {
		t.Fatal("ExecuteWorker err = nil, want the pinned account's failure")
	}
	want := []string{"Bearer key-work"}
	if got := httpDoer.Auths(); !slices.Equal(got, want) {
		t.Fatalf("auth headers = %v, want only the pinned account %v", got, want)
	}
}

// agySpec is the agent definition the antigravity backend installs.
func agySpec() agent.AgyAgentSpec {
	return agent.AgyAgentSpec{
		Name:        agent.AgyAgentName,
		Description: "Endmin harness driver.",
		Server:      "workflow",
		Tools:       []string{"workflow_read"},
		Body:        prompt.Content("Only the mcp_workflow_* tools are available."),
	}
}

func permissionScript() testkit.Script {
	return testkit.Script{
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: "tc1",
				Kind:       acp.ToolKindEdit,
				Title:      "Edit a.txt",
				Locations:  []acp.ToolCallLocation{{Path: "a.txt"}},
			},
			Options: []acp.PermissionOption{
				{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
				{OptionID: "reject-once", Name: "Reject once", Kind: acp.PermissionRejectOnce},
			},
		},
	}
}

func TestPolicyRejectSelectsRejectOption(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
			return agent.Decision{Verdict: agent.VerdictReject}, nil
		})
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err != nil {
		t.Fatal(err)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "reject-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

func TestPolicyInvalidOptionIsRejected(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
			return agent.Decision{Verdict: agent.VerdictAllow, OptionID: "bogus"}, nil
		})
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err == nil {
		t.Fatal("expected error for invalid option")
	}
	if outcomes := fake.Outcomes(); len(outcomes) != 0 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

func TestPermissionTimeoutRejects(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.PermissionTimeout = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err != nil {
		t.Fatal(err)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "reject-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	waitEvent(t, sub, agent.EventPermissionRequest, time.Second)
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || data.OptionID != "reject-once" || data.Cancelled {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
}

func TestRespondPermissionFlow(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")})
		results <- result{stop: stop, err: err}
	}()
	event := waitEvent(t, sub, agent.EventPermissionRequest, 2*time.Second)
	prompt, ok := event.Data.(agent.PermissionPrompt)
	if !ok {
		t.Fatalf("permission prompt = %+v", event.Data)
	}
	if prompt.RequestID == "" || prompt.ToolCall.ToolCallID != "tc1" || len(prompt.Options) != 3 {
		t.Fatalf("permission prompt = %+v", prompt)
	}
	if err := rt.RespondPermission(prompt.RequestID, "bogus"); !errors.Is(err, agent.ErrInvalidOption) {
		t.Fatalf("error = %v", err)
	}
	if err := rt.RespondPermission("missing", "allow-once"); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("error = %v", err)
	}
	if err := rt.RespondPermission(prompt.RequestID, "allow-once"); err != nil {
		t.Fatal(err)
	}
	out := <-results
	if out.err != nil || out.stop != acp.StopEndTurn {
		t.Fatalf("result = %+v", out)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "allow-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || data.RequestID != prompt.RequestID || data.OptionID != "allow-once" {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
}

func allowAll() agent.PermissionPolicy {
	return agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
		return agent.Decision{Verdict: agent.VerdictAllow}, nil
	})
}

func TestFileSystemReadAndWrite(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	source := filepath.Join(session.Cwd(), "notes.txt")
	if err := os.WriteFile(source, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt"}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "a\nb\nc\n" {
		t.Fatalf("content = %q", read.Content)
	}
	line, limit := 2, 1
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "notes.txt", Line: &line, Limit: &limit}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "b" {
		t.Fatalf("content = %q", read.Content)
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "sub/new.txt", Content: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "sub", "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "hi" {
		t.Fatalf("written = %q", written)
	}
}

func TestFileSystemDeniesPathEscape(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session := newSession(t, rt)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: secret}, &read); err == nil {
		t.Fatal("absolute escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "../secret.txt"}, &read); err == nil {
		t.Fatal("relative escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: filepath.Join(outside, "x.txt"), Content: "x"}, nil); err == nil {
		t.Fatal("write escape allowed")
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("escaped write happened: %v", err)
	}
	link := filepath.Join(session.Cwd(), "escape")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported on Windows: %v", err)
		}
		t.Fatal(err)
	}
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: "escape/secret.txt"}, &read); err == nil {
		t.Fatal("symlink escape allowed")
	}
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "escape/new.txt", Content: "x"}, nil); err == nil {
		t.Fatal("symlink write escape allowed")
	}
}

func TestFileSystemAllowsAddDirs(t *testing.T) {
	shared := t.TempDir()
	file := filepath.Join(shared, "shared.txt")
	if err := os.WriteFile(file, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt, fake := newRuntime(t, func(o *agent.Options) { o.Policy = allowAll() })
	session, err := rt.NewSession(context.Background(), agent.SessionOptions{Cwd: t.TempDir(), AddDirs: []string{shared}})
	if err != nil {
		t.Fatal(err)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: file}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "shared" {
		t.Fatalf("content = %q", read.Content)
	}
}

func TestWriteRequiresPermission(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.PermissionTimeout = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: "denied.txt", Content: "x"}, nil)
	if err == nil {
		t.Fatal("write without permission allowed")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(session.Cwd(), "denied.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("denied write happened: %v", err)
	}
}

const (
	envHelperOut    = "APIAGENT_TEST_ENV_OUT"
	envHelperServer = "APIAGENT_TEST_SERVER_ENV"
)

func TestMCPEnvHelperProcess(t *testing.T) {
	path := os.Getenv(envHelperOut)
	if path == "" {
		return
	}
	data := os.Getenv("TMPDIR") + "\n" + os.Getenv(envHelperServer) + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestStarterPassesEnvToMCPDial(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	rt, err := agent.New(t.Context(), agent.Options{
		Starter: agent.APIStarter(agent.APIOptions{
			Client:  &fakeCompleter{},
			Models:  []string{"openai/gpt-5"},
			Default: "openai/gpt-5",
		}),
		Env: []string{"TMPDIR=/scratch-tmp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(ctx); err != nil {
			t.Errorf("close runtime: %v", err)
		}
	})
	_, err = rt.NewSession(t.Context(), agent.SessionOptions{
		Cwd: t.TempDir(),
		McpServers: []acp.McpServer{{
			Name:    "env",
			Command: os.Args[0],
			Args:    []string{"-test.run=TestMCPEnvHelperProcess"},
			Env: []acp.EnvVar{
				{Name: envHelperOut, Value: out},
				{Name: envHelperServer, Value: "server"},
			},
		}},
	})
	if err == nil {
		t.Fatal("expected the helper process to fail the MCP handshake")
	}
	data, readErr := os.ReadFile(out)
	if readErr != nil {
		t.Fatalf("read helper output: %v (session error: %v)", readErr, err)
	}
	if got, want := string(data), "/scratch-tmp\nserver\n"; got != want {
		t.Fatalf("helper env = %q, want %q", got, want)
	}
}

func TestScratchRedirectsTempFileSystem(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = allowAll()
		o.ScratchDir = t.TempDir()
	})
	root := rt.ScratchDir()
	if root == "" {
		t.Fatal("scratch dir is not configured")
	}
	session := newSession(t, rt)
	unique := fmt.Sprintf("endmin-scratch-%d", time.Now().UnixNano())
	real := filepath.Join(os.TempDir(), unique, "a.txt")
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: real, Content: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), unique)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the real temp path was written: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, unique, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("content = %q", data)
	}
	var read acp.ReadTextFileResult
	if err := fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session.ID(), Path: real}, &read); err != nil {
		t.Fatal(err)
	}
	if read.Content != "hello" {
		t.Fatalf("content = %q", read.Content)
	}
	local := filepath.Join(session.Cwd(), "local.txt")
	if err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: local, Content: "workspace"}, nil); err != nil {
		t.Fatal(err)
	}
	localData, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if string(localData) != "workspace" {
		t.Fatalf("workspace content = %q", localData)
	}
	redirected := false
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "local.txt" {
			redirected = true
			return filepath.SkipAll
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if redirected {
		t.Fatal("the workspace file was redirected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the scratch dir survived close: %v", err)
	}
}

func TestScratchRejectsSymlinkEscape(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = allowAll()
		o.ScratchDir = t.TempDir()
	})
	session := newSession(t, rt)
	unique := fmt.Sprintf("endmin-scratch-%d", time.Now().UnixNano())
	if err := os.MkdirAll(filepath.Join(rt.ScratchDir(), unique), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rt.ScratchDir(), unique, "escape")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported on Windows: %v", err)
		}
		t.Fatal(err)
	}
	target := filepath.Join(os.TempDir(), unique, "escape", "x.txt")
	err := fake.Call(context.Background(), acp.MethodWriteTextFile, acp.WriteTextFileParams{SessionID: session.ID(), Path: target, Content: "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "path outside workspace") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the symlink escape happened: %v", err)
	}
}

func TestScratchCleanedOnSpawnFailure(t *testing.T) {
	parent := t.TempDir()
	starter := func(context.Context, acp.Config, []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		return nil, nil, nil, errors.New("spawn failed")
	}
	if _, err := agent.New(t.Context(), agent.Options{ScratchDir: parent, Starter: starter}); err == nil {
		t.Fatal("spawn failure was ignored")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("scratch entries remain after a spawn failure: %v", entries)
	}
}

func failoverSession(t *testing.T, comp agent.Completer, models, fallbacks []string) (*agent.Runtime, *agent.Session, *agent.Subscription) {
	t.Helper()
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, Models: models, Default: models[0]}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != nil {
		payload, err := json.Marshal(fallbacks)
		if err != nil {
			t.Fatal(err)
		}
		if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	return rt, session, sub
}

func TestPromptFailsOverOnClassifiedErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"rate limit", &llm.HTTPError{Status: 429}, "rate limited"},
		{"no key", fmt.Errorf("%w: openai", llm.ErrNoKey), "no API key"},
		{"auth", fmt.Errorf("%w: openai", llm.ErrAuth), "authentication failed"},
		{"provider", &llm.HTTPError{Status: 500}, "provider unavailable"},
		{"quota", &llm.HTTPError{Status: 402}, "quota exhausted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
				if n == 1 {
					return llm.ChatResponse{}, tc.err
				}
				return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
			}}
			_, session, sub := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
			stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
			if err != nil {
				t.Fatalf("prompt: %v", err)
			}
			if stop != acp.StopEndTurn {
				t.Fatalf("stop = %q, want end_turn", stop)
			}
			requests := comp.Requests()
			if len(requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(requests))
			}
			if requests[1].Provider != "zai" || requests[1].Model != "glm-5" {
				t.Fatalf("retry provider/model = %q/%q, want zai/glm-5", requests[1].Provider, requests[1].Model)
			}
			users := 0
			for _, message := range requests[1].Messages {
				if message.Role == "user" {
					users++
				}
			}
			if users != 1 {
				t.Fatalf("retry history holds %d user messages, want 1: %+v", users, requests[1].Messages)
			}
			want := "Switched to zai/glm-5 (openai/gpt-5: " + tc.reason + ")"
			var notices []string
			var updates []acp.ConfigOptionUpdate
			for _, event := range drain(sub) {
				switch event.Type {
				case agent.EventMessageChunk:
					if chunk, ok := event.Data.(agent.TextChunk); ok {
						notices = append(notices, chunk.Content.Text)
					}
				case agent.EventSessionUpdate:
					data, ok := event.Data.(agent.SessionUpdateData)
					if !ok || data.Kind != acp.UpdateConfigOption {
						continue
					}
					var update acp.ConfigOptionUpdate
					if err := json.Unmarshal(data.Update, &update); err != nil {
						t.Fatalf("config update: %v", err)
					}
					updates = append(updates, update)
				}
			}
			if !contains(notices, want) {
				t.Fatalf("notices = %q, want %q", notices, want)
			}
			if len(updates) != 1 || len(updates[0].ConfigOptions) != 1 {
				t.Fatalf("config updates = %+v", updates)
			}
			if option := updates[0].ConfigOptions[0]; option.ID != "model" || option.CurrentValue != "zai/glm-5" {
				t.Fatalf("config option = %+v", option)
			}
			if got := session.Model(); got != "zai/glm-5" {
				t.Fatalf("session model = %q, want zai/glm-5", got)
			}
		})
	}
}

func TestPromptFailoverStopsAtExhaustion(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429, Body: "slow down"}
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5", "openai/gpt-5"})
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil {
		t.Fatal("an exhausted fallback list must fail the turn")
	}
	want := "model: all models exhausted - openai/gpt-5: rate limited; zai/glm-5: rate limited"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to hold %q", err.Error(), want)
	}
	if got := len(comp.Requests()); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestPromptWithoutFallbacksKeepsTheError(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5"}, nil)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "all models exhausted") {
		t.Fatalf("err = %v", err)
	}
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestPromptDoesNotFailOverWhenCancelled(t *testing.T) {
	comp := &fakeCompleter{hook: func(ctx context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, context.Canceled
	}}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := session.Prompt(ctx, []acp.ContentBlock{acp.TextBlock("go")}); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("prompt err = %v", err)
	}
	if got := len(comp.Requests()); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

// overflowBody is the provider wording that both failover.Classify and
// failover.IsContextOverflow treat as a context-window rejection.
const overflowBody = "maximum context length exceeded"

const overflowWindow = 1500

// rejectedBody is a request rejection that is not about the context window, so
// compaction cannot help and the model has to be benched instead.
const rejectedBody = "invalid_params"

// clippingSession mirrors failoverSession but pins a small context window so
// compaction has something to shrink. ContextWindow is not part of the shared
// helper because every other failover test relies on the default window.
func clippingSession(t *testing.T, comp agent.Completer, models, fallbacks []string, window int) (*agent.Runtime, *agent.Session, *agent.Subscription) {
	t.Helper()
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:        comp,
		Models:        models,
		Default:       models[0],
		ContextWindow: func(string) int { return window },
	}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != nil {
		payload, err := json.Marshal(fallbacks)
		if err != nil {
			t.Fatal(err)
		}
		if err := session.SetConfig(t.Context(), "model_fallbacks", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	return rt, session, sub
}

// requestBytes is the replayable size of one request, the unit compaction
// shrinks.
func requestBytes(request llm.ChatRequest) int64 {
	var total int64
	for _, message := range request.Messages {
		total += int64(len(message.Content) + len(message.ToolCallID))
		for _, call := range message.ToolCalls {
			total += int64(len(call.Arguments))
		}
	}
	return total
}

// sameCacheKey fails the test unless every request shares the first one's
// cache key. Compaction leaves the system prompt and tool list unchanged, so the
// key that routes the session to its cache must survive it.
func sameCacheKey(t *testing.T, requests []llm.ChatRequest) {
	t.Helper()
	if len(requests) == 0 || requests[0].CacheKey == "" {
		t.Fatalf("the first request carries no cache key: %+v", requests)
	}
	for i, request := range requests {
		if request.CacheKey != requests[0].CacheKey {
			t.Fatalf("request %d cache key = %q, want %q across compaction", i, request.CacheKey, requests[0].CacheKey)
		}
	}
}

func TestPromptCompactsAndRetriesTheSameModelOnContextOverflow(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	_, session, sub := clippingSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"}, overflowWindow)
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want a single same-model retry", len(requests))
	}
	// A context overflow is our own prompt's fault, so the retry must stay on the
	// same model instead of benching it and switching.
	if requests[1].Provider != requests[0].Provider || requests[1].Model != requests[0].Model {
		t.Fatalf("retry provider/model = %q/%q, want the same openai/gpt-5", requests[1].Provider, requests[1].Model)
	}
	if got, want := requestBytes(requests[1]), requestBytes(requests[0]); got >= want {
		t.Fatalf("retry messages are %d bytes, want fewer than the original %d", got, want)
	}
	sameCacheKey(t, requests)
	for _, chunk := range chunkText(drain(sub), agent.EventMessageChunk) {
		if strings.Contains(chunk, "Switched to") {
			t.Fatalf("an overflow retry must not announce a model switch, got %q", chunk)
		}
	}
}

func TestPromptExhaustsAfterARepeatedContextOverflow(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: overflowBody}
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5"}, nil, overflowWindow)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err == nil {
		t.Fatal("a repeated context overflow with no fallback must fail the turn")
	}
	// The exhausted error crosses the ACP boundary, so the slot and the attempt
	// list surface in the RPC message rather than as a *failover.ExhaustedError.
	if !strings.Contains(err.Error(), "model: all models exhausted - openai/gpt-5: request rejected") {
		t.Fatalf("err = %q, want the model slot exhausted after one compaction", err.Error())
	}
	if got := len(comp.Requests()); got != 2 {
		t.Fatalf("requests = %d, want 2 (one compacted retry, then exhaustion)", got)
	}
}

func TestPromptFailsOverWithoutCompactingOnANonOverflowRejection(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: rejectedBody}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"}, overflowWindow)
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 4000))})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	wire, err := json.Marshal([]any{requests[0].Messages, requests[0].Tools})
	if err != nil {
		t.Fatal(err)
	}
	if least, most := requestBytes(requests[0])/4, len(wire)/4; least <= overflowWindow/2 || most >= overflowWindow*80/100 {
		t.Fatalf("precondition: prompt = %d to %d tokens, want it above the compaction target and below the watermark of the %d window", least, most, overflowWindow)
	}
	// A rejection that is not about the context window cannot be fixed by
	// compacting, so the fallback replays the same history uncompacted.
	if got, want := requestBytes(requests[1]), requestBytes(requests[0]); got != want {
		t.Fatalf("fallback messages are %d bytes, want the uncompacted %d", got, want)
	}
	// The cache key follows the provider, whose cache is a different one.
	if !strings.HasSuffix(requests[1].CacheKey, ":zai") {
		t.Fatalf("fallback cache key = %q, want it scoped to the zai provider", requests[1].CacheKey)
	}
	if requests[1].Provider != "zai" || requests[1].Model != "glm-5" {
		t.Fatalf("retry provider/model = %q/%q, want the zai/glm-5 fallback", requests[1].Provider, requests[1].Model)
	}
}

func TestUsageAfterFailoverDescribesTheFallbackRequest(t *testing.T) {
	const fallbackWindow = 1000
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
		}
		return llm.ChatResponse{Content: "ok", FinishReason: "stop", Usage: json.RawMessage(`{"completion_tokens":5}`)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{
		Client:  comp,
		Models:  []string{"openai/gpt-5", "zai/glm-5"},
		Default: "openai/gpt-5",
		ContextWindow: func(model string) int {
			return map[string]int{"openai/gpt-5": 200_000, "zai/glm-5": fallbackWindow}[model]
		},
	}, &fakeMCP{tools: testTools()})
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", `["zai/glm-5"]`); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 40_000))}); err != nil {
		t.Fatal(err)
	}
	var reported []acp.UsageUpdate
	for _, event := range drain(sub) {
		if usage, ok := event.Data.(acp.UsageUpdate); ok {
			reported = append(reported, usage)
		}
	}
	if len(reported) != 1 {
		t.Fatalf("usage updates = %d, want 1", len(reported))
	}
	if reported[0].Size != fallbackWindow {
		t.Fatalf("usage size = %d, want the fallback window of %d", reported[0].Size, fallbackWindow)
	}
	if reported[0].Used <= 0 || reported[0].Used > fallbackWindow {
		t.Fatalf("usage = %d tokens, want the estimate of the compacted prompt that was sent", reported[0].Used)
	}
}

func TestPromptExhaustsOnANonOverflowRejectionWithoutFallbacks(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{}, &llm.HTTPError{Status: 400, Body: rejectedBody}
	}}
	_, session, _ := clippingSession(t, comp, []string{"openai/gpt-5"}, nil, 400)
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "model: all models exhausted") {
		t.Fatalf("err = %v, want the model slot exhausted", err)
	}
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1 (no same-model retry)", got)
	}
}

func TestPromptCompactsProactivelyAtTheWatermark(t *testing.T) {
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		if n == 1 {
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
				// A prompt count past 80% of the 400-token window moves the
				// watermark even though the request itself succeeded.
				Usage: json.RawMessage(`{"prompt_tokens":1000,"completion_tokens":5}`),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 4000)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return 400 }}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "workflow", Command: "bridge"}}})
	if err != nil {
		t.Fatal(err)
	}
	stop, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("stop = %q, want end_turn", stop)
	}
	requests := comp.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	sameCacheKey(t, requests)
	toolOutput := ""
	for _, message := range requests[1].Messages {
		if message.Role == "tool" {
			toolOutput = message.Content
		}
	}
	if toolOutput == "" {
		t.Fatalf("the compacted turn lost its tool result: %+v", requests[1].Messages)
	}
	// Pass 3 clips the single oversized blob, so the tool result no longer
	// replays in full.
	if len(toolOutput) >= 4000 || strings.Contains(toolOutput, strings.Repeat("x", 4000)) {
		t.Fatalf("tool output = %d bytes, want it clipped", len(toolOutput))
	}
	if !strings.Contains(toolOutput, "is saved at") {
		t.Fatalf("clipped tool output = %q, want the note naming the saved whole", toolOutput)
	}
}

// TestCompactionKeepsThePinnedPromptAndBumpsTheGeneration guards the two things
// the host re-injects memory on: the system prompt stays pinned at history[0]
// across a compaction, and the session reports the compaction generation so a
// client can tell the prompt it injected may be gone. Turn 2 reports a prompt
// count past the watermark, so turn 3 is the turn that actually compacts.
func TestCompactionKeepsThePinnedPromptAndBumpsTheGeneration(t *testing.T) {
	pinned := "standing instructions: follow the rules"
	comp := &fakeCompleter{hook: func(_ context.Context, _ llm.ChatRequest, n int) (llm.ChatResponse, error) {
		switch n {
		case 1:
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a.go"}`}},
				FinishReason: "tool_calls",
			}, nil
		case 2:
			return llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call-2", Name: "read", Arguments: `{"path":"b.go"}`}},
				FinishReason: "tool_calls",
				Usage:        json.RawMessage(`{"prompt_tokens":1000,"completion_tokens":5}`),
			}, nil
		}
		return llm.ChatResponse{Content: "done", FinishReason: "stop"}, nil
	}}
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
		return mcp.Result{Text: strings.Repeat("x", 4000)}, nil
	}}
	rt := apiagentNewRuntime(t, agent.APIOptions{Client: comp, ContextWindow: func(string) int { return 400 }}, handler)
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{
		Cwd:          t.TempDir(),
		SystemPrompt: prompt.Content(pinned),
		McpServers:   []acp.McpServer{{Name: "workflow", Command: "bridge"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := session.CompactionGen(); got != 0 {
		t.Fatalf("CompactionGen before any compaction = %d, want 0", got)
	}
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	requests := comp.Requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3 (two tool turns, one compacted turn)", len(requests))
	}
	if got := session.CompactionGen(); got < 1 {
		t.Fatalf("CompactionGen = %d, want the compacted generation", got)
	}
	sameCacheKey(t, requests)
	for _, request := range requests {
		if len(request.Messages) == 0 {
			t.Fatalf("request has no messages: %+v", request)
		}
		first := request.Messages[0]
		if first.Role != "system" || !strings.Contains(first.Content, pinned) {
			t.Fatalf("history[0] = %+v, want the pinned system prompt kept", first)
		}
	}
}

func TestSetModelRejectsUnlistedModels(t *testing.T) {
	comp := &fakeCompleter{}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5"}, nil)
	err := session.SetModel(t.Context(), "nobody/model")
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("SetModel err = %v", err)
	}
	if err := session.SetModel(t.Context(), "openai/gpt-5"); err != nil {
		t.Fatalf("listed model rejected: %v", err)
	}
}

func TestSetConfigRejectsUnlistedModelsAndBadFallbacks(t *testing.T) {
	comp := &fakeCompleter{}
	_, session, _ := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	if err := session.SetConfig(t.Context(), "model", "nobody/model"); err == nil {
		t.Fatal("setConfig accepted an unlisted model")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", "zai/glm-5"); err == nil {
		t.Fatal("setConfig accepted a non-array fallback list")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", `["zai/glm-5","broken"]`); err == nil {
		t.Fatal("setConfig accepted a fallback without provider/id")
	}
	if err := session.SetConfig(t.Context(), "model_fallbacks", `["zai/glm-5"]`); err != nil {
		t.Fatalf("valid fallbacks rejected: %v", err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestPromptDiscardsPartialReplyOnFailover(t *testing.T) {
	comp := &fakeStreamer{hook: func(_ context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error) {
		if req.Provider == "openai" {
			onDelta(llm.Delta{Content: "Hel"})
			return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
		}
		onDelta(llm.Delta{Content: "Hello"})
		return llm.ChatResponse{Content: "Hello", FinishReason: "stop"}, nil
	}}
	_, session, sub := failoverSession(t, comp, []string{"openai/gpt-5", "zai/glm-5"}, []string{"zai/glm-5"})
	_, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("go")})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("prompt err = %v, want the 429 surfaced because text already reached the client", err)
	}
	// The partial reply is already on screen, so failover must not happen: a
	// second model would interleave a fresh answer with the visible prefix.
	if got := len(comp.Requests()); got != 1 {
		t.Fatalf("requests = %d, want 1 (no fallback after a partial reply)", got)
	}
	for _, message := range chunkText(drain(sub), agent.EventMessageChunk) {
		if strings.Contains(message, "discarded") || strings.Contains(message, "Switched to") {
			t.Fatalf("a partial reply must not emit a failover notice, got %q", message)
		}
	}
}

func TestAntigravityWorkerPassesAnEffortTheModelLists(t *testing.T) {
	catalog := func(context.Context) ([]specpkg.Model, error) {
		return []specpkg.Model{{ID: "gemini-4-carbon", Efforts: []string{"low", "medium", "high"}}, {ID: "orchestrator"}}, nil
	}
	cases := []struct {
		model, effort string
		want          []string
	}{
		{"antigravity/gemini-4-carbon", "xhigh", []string{"--model", "gemini-4-carbon", "--effort", "high"}},
		{"antigravity/gemini-4-carbon", specpkg.LeastEffort, []string{"--model", "gemini-4-carbon", "--effort", "low"}},
		{"antigravity/gemini-4-carbon-medium", "high", []string{"--model", "gemini-4-carbon-medium", "--log-file"}},
		{"antigravity/orchestrator", "high", []string{"--model", "orchestrator", "--log-file"}},
		{"antigravity/gemini-4-carbon:low", "high", []string{"--model", "gemini-4-carbon", "--effort", "low"}},
		{"antigravity/gemini-4-carbon:max", "", []string{"--model", "gemini-4-carbon", "--effort", "high"}},
	}
	for _, tc := range cases {
		agy := &runner{}
		registry := agent.NewBackendRegistry(agent.BackendDeps{Runner: agy, LookPath: lookupFound, AgyCatalog: catalog})
		b, ok := registry.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		if _, err := b.ExecuteWorker(context.Background(), agent.WorkerRequest{Model: tc.model, Effort: tc.effort, Prompt: "hi"}); err != nil {
			t.Fatal(err)
		}
		calls := agy.Calls()
		if len(calls) != 1 || !slices.Equal(calls[0].Args[:len(tc.want)], tc.want) {
			t.Errorf("%s at %s: args = %q, want them to start %q", tc.model, tc.effort, calls, tc.want)
		}
	}
}

func TestARegistryWithASourceFollowsTheConfig(t *testing.T) {
	cfg := specpkg.ModelConfig{}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:   cfg,
		LookPath: lookupFound,
		Source:   func() (specpkg.ModelConfig, error) { return cfg, nil },
	})
	if _, _, err := registry.Resolve("acpagent/fast"); err == nil {
		t.Fatal("an unknown provider resolved")
	}
	cfg = specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"acpagent": {Kind: specpkg.ProviderKindACP, Command: "agent-bin", Models: []string{"fast"}},
	}}
	b, _, err := registry.Resolve("acpagent/fast")
	if err != nil {
		t.Fatalf("a provider added to the config: %v", err)
	}
	if b.Kind() != agent.KindACP {
		t.Fatalf("kind = %v", b.Kind())
	}
	cfg.ExcludeProviders = []string{"acpagent"}
	if ok, _ := registry.Runnable(t.Context())("acpagent/fast"); ok {
		t.Fatal("an excluded provider is still runnable")
	}
}
