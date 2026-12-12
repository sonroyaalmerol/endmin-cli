package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

func TestACPDriverRunsRawArgvWithoutAgyProfile(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	recorder := &argvRecorder{}
	agentDir := t.TempDir()
	c, err := New(
		WithAgentDir(agentDir),
		WithStarter(recorder.starter(starter.Starter())),
		WithHome(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithCancelGrace(500*time.Millisecond),
		WithDriver(ACPDriver("/usr/local/bin/other-agent", "--stdio", "--profile", "fast")),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	if got := c.Driver(); got != "acp" {
		t.Fatalf("Driver() = %q, want acp", got)
	}
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	args := recorder.first(t)
	if want := []string{"--stdio", "--profile", "fast"}; !slices.Equal(args, want) {
		t.Fatalf("argv = %v, want %v", args, want)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "agy", "gemini")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the acp driver must not install an agy profile, stat err = %v", err)
	}
	if run.profile != nil {
		t.Fatalf("the acp driver must not carry a profile, got %+v", run.profile)
	}
	if got := run.State().Driver; got != "acp" {
		t.Fatalf("state driver = %q, want acp", got)
	}
	if got := run.provider; got != "ACP" {
		t.Fatalf("provider name = %q, want ACP", got)
	}
}

func TestACPDriverRequiresACommand(t *testing.T) {
	for _, path := range []string{"", "   "} {
		if _, err := ACPDriver(path).Prepare(context.Background(), DriverEnv{}); !errors.Is(err, ErrDriverCommand) {
			t.Fatalf("ACPDriver(%q) err = %v, want ErrDriverCommand", path, err)
		}
	}
	cfg, err := ACPDriver("/usr/local/bin/other-agent").Prepare(context.Background(), DriverEnv{RunID: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RawArgs || cfg.Path != "/usr/local/bin/other-agent" || cfg.profile != nil || len(cfg.Args) != 0 {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestAgyDriverPreparesTheDefaultProvider(t *testing.T) {
	cfg, err := AgyDriver("").Prepare(context.Background(), DriverEnv{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Path != "" || cfg.RawArgs || cfg.profile != nil {
		t.Fatalf("probe config = %+v", cfg)
	}
	if cfg.ExpectVersion != agent.VerifiedAgyVersion || cfg.ProviderName != workflow.ProviderName {
		t.Fatalf("probe config = %+v", cfg)
	}
	if got := AgyDriver("").Name(); got != "agy" {
		t.Fatalf("Name() = %q, want agy", got)
	}
}

func TestDefaultDriverIsAgy(t *testing.T) {
	c, err := New(WithAgentDir(t.TempDir()), WithAgyPath("/usr/local/bin/agy"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	if got := c.Driver(); got != "agy" {
		t.Fatalf("Driver() = %q, want agy", got)
	}
	if got := c.opts.driver.(agyDriver).path; got != "/usr/local/bin/agy" {
		t.Fatalf("driver path = %q, want the WithAgyPath value", got)
	}
}

func TestAPIDriverRequiresAPrimaryModel(t *testing.T) {
	dir := t.TempDir()
	cfg, err := APIDriver(APIOptions{}).Prepare(context.Background(), DriverEnv{AgentDir: dir})
	if !errors.Is(err, ErrNoPrimaryModel) {
		t.Fatalf("err = %v, want ErrNoPrimaryModel", err)
	}
	if cfg.Path != "" {
		t.Fatalf("config = %+v", cfg)
	}
	if got := APIDriver(APIOptions{}).Name(); got != "api" {
		t.Fatalf("Name() = %q, want api", got)
	}
}

func TestAPIDriverPrefersTheEnvironmentModel(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("ZAI_API_KEY", "test-key")
	dir := t.TempDir()
	path := filepath.Join(dir, "workflow-models.json")
	if err := os.WriteFile(path, []byte(`{"roles":{"primary":["openai/gpt-5"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := APIDriver(APIOptions{MaxTurns: 3}).Prepare(context.Background(), DriverEnv{AgentDir: dir, Model: "zai/glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Path != "endmin-api" || cfg.ProviderName != "API" || cfg.ExpectVersion != "" || cfg.profile != nil {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.Starter == nil {
		t.Fatal("the api driver must provide a starter")
	}
}

type stubSecrets map[string]string

func (s stubSecrets) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

func TestAPIDriverUsesTheInjectedModelConfig(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	dir := t.TempDir()
	path := filepath.Join(dir, "workflow-models.json")
	if err := os.WriteFile(path, []byte(`{"roles":{"primary":["openai/disk-model"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	env := DriverEnv{
		AgentDir: dir,
		ModelConfig: func() (modelconfig.Config, error) {
			calls++
			return modelconfig.Parse([]byte(`{"roles":{"primary":["zai/injected-model"]}}`), nil)
		},
		Secrets: stubSecrets{"provider/zai": "db-key"},
	}
	cfg, err := APIDriver(APIOptions{}).Prepare(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("model config calls = %d, want 1", calls)
	}
	if cfg.Starter == nil {
		t.Fatal("the api driver must provide a starter")
	}
	if _, err := APIDriver(APIOptions{}).Prepare(context.Background(), DriverEnv{AgentDir: dir}); err != nil {
		t.Fatalf("disk fallback err = %v", err)
	}
}

func TestAPIDriverUsesTheGuardedDoer(t *testing.T) {
	t.Setenv("LOCAL_API_KEY", "test-key")
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)); err != nil {
			return
		}
	}))
	defer server.Close()
	doc := []byte(`{"providers":{"local":{"baseURL":"` + server.URL + `/v1"}},"roles":{"primary":["local/m"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	guarded := (&netguard.Policy{}).Client()
	c, err := New(WithAgentDir(t.TempDir()), WithDriver(APIDriver(APIOptions{})), WithDoer(guarded))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if env := c.driverEnv("run", t.TempDir(), nil, ""); env.Doer != guarded {
		t.Fatalf("driver env doer = %T", env.Doer)
	}
	cfg, err := APIDriver(APIOptions{}).Prepare(t.Context(), DriverEnv{AgentDir: t.TempDir(), ModelConfig: load, Doer: guarded})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Starter == nil {
		t.Fatal("the api driver returned no starter")
	}
	models, err := load()
	if err != nil {
		t.Fatal(err)
	}
	keys := llm.KeyResolver{Providers: models.Providers, Env: func(string) string { return "test-key" }}
	req := llm.ChatRequest{Provider: "local", Model: "m", Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	if _, err := llm.NewClient(models, keys, guarded).Complete(t.Context(), req); !errors.Is(err, netguard.ErrBlocked) {
		t.Fatalf("guarded complete err = %v, want ErrBlocked", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the guarded client reached the server %d times", hits.Load())
	}
	if _, err := llm.NewClient(models, keys, nil).Complete(t.Context(), req); err != nil {
		t.Fatalf("unguarded complete: %v", err)
	}
	if hits.Load() == 0 {
		t.Fatal("the unguarded client did not reach the server")
	}
}

func TestAPIDriverPreflightsEveryStage(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	doc := []byte(`{"providers":{"local":{"baseURL":"http://127.0.0.1:1","apiKeyEnv":"LOCAL_KEY"}},"stages":{"design":["local/model"]},"roles":{"primary":["openai/gpt-5"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	_, err := APIDriver(APIOptions{}).Prepare(t.Context(), DriverEnv{RunID: "run-1", AgentDir: t.TempDir(), ModelConfig: load})
	var stageErr *ErrStageModel
	if !errors.As(err, &stageErr) {
		t.Fatalf("err = %v, want ErrStageModel", err)
	}
	if stageErr.Stage != modelconfig.StageDesign {
		t.Fatalf("stage = %q, want design", stageErr.Stage)
	}
	want := "Design stage: no runnable model — local/model: no API key (Settings → Providers → Local)"
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
}

func TestAPIDriverAcceptsAStageWithOneRunnableFallback(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	doc := []byte(`{"stages":{"design":["ollama-cloud/glm-5","openai/gpt-5"]},"roles":{"primary":["openai/gpt-5"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	if _, err := APIDriver(APIOptions{}).Prepare(t.Context(), DriverEnv{RunID: "run-1", AgentDir: t.TempDir(), ModelConfig: load}); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
}

func TestAPIDriverModelUnionHoldsStagesAndRoles(t *testing.T) {
	doc := []byte(`{"stages":{"design":["zai/design","openai/shared"],"research":["zai/research"]},"roles":{"primary":["antigravity/gemini-x","openai/shared","zai/primary"],"scout":["zai/scout"],"classifier":["zai/*"]}}`)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"zai/pin", "zai/design", "openai/shared", "zai/research", "zai/primary", "zai/scout"}
	if got := modelUnion(cfg, "zai/pin"); !slices.Equal(got, want) {
		t.Fatalf("union = %q, want %q", got, want)
	}
	if got := modelUnion(cfg, ""); slices.Contains(got, "") {
		t.Fatalf("union = %q", got)
	}
}

func TestAPIDriverAdvertisesStageModels(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("ZAI_API_KEY", "test-key")
	doc := []byte(`{"stages":{"design":["zai/design"]},"roles":{"primary":["openai/gpt-5"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	driverCfg, err := APIDriver(APIOptions{}).Prepare(t.Context(), DriverEnv{AgentDir: t.TempDir(), ModelConfig: load})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := agent.New(t.Context(), agent.Options{Starter: driverCfg.Starter, Logger: slog.New(slog.DiscardHandler)})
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
	session, err := rt.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	models := session.Models()
	if models == nil {
		t.Fatal("the api session advertises no models")
	}
	var keys []string
	for _, model := range models.AvailableModels {
		keys = append(keys, model.ModelID)
	}
	for _, want := range []string{"zai/design", "openai/gpt-5"} {
		if !slices.Contains(keys, want) {
			t.Fatalf("models = %q, want %q", keys, want)
		}
	}
}

func TestAPIDriverSkipsPreflightForProbes(t *testing.T) {
	doc := []byte(`{"stages":{"design":["ollama-cloud/glm-5"]},"roles":{"primary":["openai/gpt-5"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	if _, err := APIDriver(APIOptions{}).Prepare(t.Context(), DriverEnv{AgentDir: t.TempDir(), ModelConfig: load}); err != nil {
		t.Fatalf("a probe must list the configured models: %v", err)
	}
}
