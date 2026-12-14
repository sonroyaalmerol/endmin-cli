package backend_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

// secretSource is a static llm.SecretSource keyed by the "provider/<name>"
// secret name the resolver asks for.
type secretSource map[string]string

func (s secretSource) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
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
	timer := time.NewTimer(2 * time.Second)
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
func modelKeys(models []ports.Model) []string {
	out := make([]string, 0, len(models))
	for _, model := range models {
		out = append(out, model.Key())
	}
	return out
}

func TestRegistryResolveAndWireModel(t *testing.T) {
	cfg := modelconfig.Config{Providers: map[string]modelconfig.Provider{
		"acpagent": {Kind: modelconfig.ProviderKindACP, Command: "agent-bin", Models: []string{"fast"}},
	}}
	registry := backend.NewRegistry(backend.Deps{Config: cfg, LookPath: lookupFound})

	tests := []struct {
		name          string
		key           string
		wantBackend   string
		wantKind      backend.Kind
		wantProvider  string
		wantID        string
		wantRuntime   string
		wantWireModel string
		wantErr       string
	}{
		{
			name:        "api provider",
			key:         "openrouter/anthropic/claude",
			wantBackend: "openrouter", wantKind: backend.KindAPI,
			wantProvider: "openrouter", wantID: "anthropic/claude",
			wantRuntime: "api", wantWireModel: "openrouter/anthropic/claude",
		},
		{
			name:        "antigravity canonical",
			key:         "antigravity/gemini-3",
			wantBackend: "antigravity", wantKind: backend.KindAntigravity,
			wantProvider: "antigravity", wantID: "gemini-3",
			wantRuntime: "antigravity", wantWireModel: "gemini-3",
		},
		{
			name:        "antigravity bare id",
			key:         "gemini-3",
			wantBackend: "antigravity", wantKind: backend.KindAntigravity,
			wantProvider: "antigravity", wantID: "gemini-3",
			wantRuntime: "antigravity", wantWireModel: "gemini-3",
		},
		{
			name:        "acp default model",
			key:         "acpagent/default",
			wantBackend: "acpagent", wantKind: backend.KindACP,
			wantProvider: "acpagent", wantID: "default",
			wantRuntime: "acp:acpagent", wantWireModel: "",
		},
		{
			name:        "acp named model",
			key:         "acpagent/fast",
			wantBackend: "acpagent", wantKind: backend.KindACP,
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
			want := ports.ModelRef{Provider: tc.wantProvider, ID: tc.wantID}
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
	cfg := modelconfig.Config{Providers: map[string]modelconfig.Provider{
		"acpagent": {Kind: modelconfig.ProviderKindACP, Command: "agent-bin", Models: []string{"fast"}},
		"openai":   {Models: []string{"gpt-x"}},
	}}
	agyCatalog := func(context.Context) ([]ports.Model, error) {
		return []ports.Model{{ID: "agy-1"}}, nil
	}

	tests := []struct {
		name       string
		policy     backend.Policy
		wantModels []string
		refused    []string
		reason     string
	}{
		{
			name:       "disable antigravity",
			policy:     backend.Policy{DisableAntigravity: true},
			wantModels: []string{"acpagent/fast", "openai/gpt-x"},
			refused:    []string{"antigravity/agy-1", "agy-1"},
			reason:     "disabled",
		},
		{
			name:       "disable acp",
			policy:     backend.Policy{DisableACP: true},
			wantModels: []string{"antigravity/agy-1", "openai/gpt-x"},
			refused:    []string{"acpagent/fast", "acpagent/default"},
			reason:     "disabled",
		},
		{
			name:       "allowed providers",
			policy:     backend.Policy{AllowedProviders: map[string]bool{"openai": true}},
			wantModels: []string{"openai/gpt-x"},
			refused:    []string{"antigravity/agy-1", "acpagent/fast", "zai/glm-4"},
			reason:     "not allowed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			registry := backend.NewRegistry(backend.Deps{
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
				_, runtimeErr := b.PrepareRuntime(ctx, backend.RuntimeEnv{})
				_, workerErr := b.ExecuteWorker(ctx, backend.WorkerRequest{Model: name + "/x", Prompt: "hi"})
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
	cfg := modelconfig.Config{Providers: map[string]modelconfig.Provider{
		"zai":      {Models: []string{"glm-4"}},
		"acpagent": {Kind: modelconfig.ProviderKindACP, Command: "agent-bin", Models: []string{"fast", "slow"}},
	}}
	registry := backend.NewRegistry(backend.Deps{
		Config: cfg,
		Secrets: secretSource{
			"provider/zai": "zai-key",
		},
		LookPath: lookupFound,
		APICatalog: func(_ context.Context, name string, _ modelconfig.Provider) ([]ports.Model, error) {
			if name != "zai" {
				return nil, nil
			}
			catalogs.wait()
			return []ports.Model{{ID: "glm-4", Name: "GLM 4"}}, nil
		},
		AgyCatalog: func(context.Context) ([]ports.Model, error) {
			catalogs.wait()
			return []ports.Model{{ID: "agy-1", Name: "Agy 1"}, {ID: "agy-2", Name: "Agy 2"}}, nil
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
	missing := backend.NewRegistry(backend.Deps{
		Config:   cfg,
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		AgyCatalog: func(context.Context) ([]ports.Model, error) {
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

func TestPrepareRuntimeAndExecuteWorker(t *testing.T) {
	cfg := modelconfig.Config{
		MaxTokens: map[string]int{"zai/model-x": 256},
		Providers: map[string]modelconfig.Provider{
			"zai":      {Models: []string{"model-x"}},
			"acpagent": {Kind: modelconfig.ProviderKindACP, Command: "agent-bin", Args: []string{"--acp"}, Env: []string{"AGENT_TOKEN=1"}, Models: []string{"fast"}},
		},
	}
	secrets := secretSource{"provider/zai": "zai-key"}
	agy := &runner{stdout: "worker said hi\n", stderr: "note"}
	httpDoer := &doer{reply: `{"choices":[{"message":{"role":"assistant","content":"api said hi"},"finish_reason":"stop"}]}`}
	registry := backend.NewRegistry(backend.Deps{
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
		spec, err := b.PrepareRuntime(ctx, backend.RuntimeEnv{})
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
		blocked := backend.NewRegistry(backend.Deps{Config: cfg, Policy: backend.Policy{AllowedProviders: map[string]bool{"antigravity": true}}})
		apiBackend, ok := blocked.Backend("zai")
		if !ok {
			t.Fatal("Backend(zai) is missing")
		}
		if _, err := apiBackend.PrepareRuntime(ctx, backend.RuntimeEnv{}); err == nil {
			t.Fatal("PrepareRuntime for a refused provider must fail")
		}
	})

	t.Run("prepare antigravity runtime", func(t *testing.T) {
		b, ok := registry.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		spec, err := b.PrepareRuntime(ctx, backend.RuntimeEnv{})
		if err != nil {
			t.Fatalf("PrepareRuntime err = %v", err)
		}
		if spec.Key != "antigravity" || spec.Path != "agy" || spec.ExpectVersion != agent.VerifiedAgyVersion {
			t.Fatalf("antigravity runtime spec = %+v", spec)
		}

		dir := t.TempDir()
		home := t.TempDir()
		spec, err = b.PrepareRuntime(ctx, backend.RuntimeEnv{
			RunID:     "run-1",
			AgentDir:  dir,
			Home:      home,
			AgentSpec: agySpec(),
		})
		if err != nil {
			t.Fatalf("PrepareRuntime with a run err = %v", err)
		}
		if spec.Agent != "endmin" || spec.GeminiDir == "" || spec.LogFile == "" || spec.Cleanup == nil {
			t.Fatalf("installed runtime spec = %+v", spec)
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
		spec, err := b.PrepareRuntime(ctx, backend.RuntimeEnv{})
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
		result, err := b.ExecuteWorker(ctx, backend.WorkerRequest{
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
	})

	t.Run("execute antigravity worker failure", func(t *testing.T) {
		failing := backend.NewRegistry(backend.Deps{
			Config:   cfg,
			LookPath: lookupFound,
			Runner:   &runner{stderr: "boom", err: errors.New("exit status 3")},
		})
		b, ok := failing.Backend("antigravity")
		if !ok {
			t.Fatal("Backend(antigravity) is missing")
		}
		result, err := b.ExecuteWorker(ctx, backend.WorkerRequest{Model: "gemini-3", Prompt: "go"})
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
		result, err := b.ExecuteWorker(ctx, backend.WorkerRequest{Model: "zai/model-x", Prompt: "hello"})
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
		if _, err := b.ExecuteWorker(ctx, backend.WorkerRequest{Model: "openai/gpt-x", Prompt: "hello"}); err == nil {
			t.Fatal("an api backend must refuse another provider's model")
		}
		if _, err := b.ExecuteWorker(ctx, backend.WorkerRequest{Model: "zai/model-x"}); err == nil {
			t.Fatal("an empty worker prompt must be refused")
		}
	})
}

// agySpec is the agent definition the antigravity backend installs.
func agySpec() agyagent.Spec {
	return agyagent.Spec{
		Name:        agyagent.AgentName,
		Description: "Endmin harness driver.",
		Server:      "workflow",
		Tools:       []string{"workflow_read"},
		Body:        "Only the mcp_workflow_* tools are available.",
	}
}
