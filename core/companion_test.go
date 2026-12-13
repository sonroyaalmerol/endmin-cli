package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type companionDriver struct {
	name    string
	cfg     DriverConfig
	prepare *atomic.Int32
}

func (d companionDriver) Name() string {
	return d.name
}

func (d companionDriver) Prepare(context.Context, DriverEnv) (DriverConfig, error) {
	if d.prepare != nil {
		d.prepare.Add(1)
	}
	return d.cfg, nil
}

func companionStore(t *testing.T, doc string) *settings.Store {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret("provider/fake", "test-key"); err != nil {
		t.Fatal(err)
	}
	return store
}

func companionCore(t *testing.T, doc string, primaryHost, companionHost *acptest.Host, prepares *atomic.Int32) *Core {
	t.Helper()
	primary := companionDriver{name: "agy", cfg: DriverConfig{Starter: primaryHost.Starter(), ProviderName: workflow.ProviderName}}
	companion := companionDriver{name: "api", cfg: DriverConfig{Starter: companionHost.Starter(), ProviderName: "API"}, prepare: prepares}
	c, err := New(
		WithAgentDir(t.TempDir()),
		WithSettings(companionStore(t, doc)),
		WithDriver(primary),
		WithCompanionDriver(companion),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithCancelGrace(500*time.Millisecond),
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
	return c
}

func companionRuntime(run *Run) *agent.Runtime {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.companion
}

func TestCompanionStaysIdleWithoutAProviderStage(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	primaryHost := acptest.NewHost()
	primaryHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, _ acp.PromptParams) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
		}
	}})
	companionHost := acptest.NewHost()
	companionHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	var prepares atomic.Int32
	c := companionCore(t, `{"providers":{"fake":{"baseURL":"http://127.0.0.1:1/v1","apiKeyEnv":"FAKE_API_KEY"}},"stages":{"research":["antigravity/x"],"design":["fake/m"]},"roles":{"primary":["fake/m"]}}`, primaryHost, companionHost, &prepares)
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for the primary turn to start")
	}
	if got := prepares.Load(); got != 0 || companionHost.Fake() != nil {
		t.Fatalf("companion prepared %d times before a provider stage", got)
	}
	if run.host.ActiveRuntime() != run.rt {
		t.Fatal("the primary stage did not run on the primary runtime")
	}
	close(release)
}

func TestCompanionStartsLazilyAndStreamsEvents(t *testing.T) {
	primaryHost := acptest.NewHost()
	primaryHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond, SessionPrefix: "agy-"})
	companionHost := acptest.NewHost()
	companionHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond, SessionPrefix: "api-"})
	var prepares atomic.Int32
	c := companionCore(t, `{"providers":{"fake":{"baseURL":"http://127.0.0.1:1/v1","apiKeyEnv":"FAKE_API_KEY"}},"stages":{"research":["fake/m"],"design":["fake/m"],"plan":["fake/m"],"execute":["fake/m"]},"roles":{"primary":["fake/m"]}}`, primaryHost, companionHost, &prepares)
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Model: "fake/m", Cwd: acptest.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 20*time.Second, func() bool {
		companion := companionRuntime(run)
		return prepares.Load() == 1 && companionHost.Fake() != nil && companion != nil && len(companion.Sessions()) > 0 && run.host.ActiveRuntime() == companion
	}, "the companion stage")
	acptest.WaitFor(t, 20*time.Second, func() bool {
		return len(companionHost.Fake().Prompts()) > 0 && run.State().Status == StatusIdle
	}, "the companion turn")
	sub := run.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	after := time.Now()
	run.host.SendUserMessage("continue the stage", endmin.SendOpts{})
	event := acptest.WaitEvent(t, sub.Events(), 20*time.Second, "the companion turn end", func(event Event) string { return event.Type }, func(event Event) bool {
		return event.Type == "turn_end" && strings.HasPrefix(event.SessionID, "api-") && event.Time.After(after)
	})
	if event.RunID != run.ID() {
		t.Fatalf("event run id = %q, want %q", event.RunID, run.ID())
	}
	companion := companionRuntime(run)
	if companion == nil {
		t.Fatal("the companion runtime did not start")
	}
	if len(companion.Sessions()) != 1 {
		t.Fatalf("companion sessions = %d, want 1 before close", len(companion.Sessions()))
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(companion.Sessions()); got != 0 {
		t.Fatalf("companion sessions = %d, want the runtime closed", got)
	}
	if got := len(run.rt.Sessions()); got != 0 {
		t.Fatalf("primary sessions = %d, want the runtime closed", got)
	}
}

func TestPreflightStagesHonoursAgyAvailability(t *testing.T) {
	doc := []byte(`{"stages":{"research":["antigravity/gemini-a"],"design":["antigravity/gemini-b"],"plan":["antigravity/gemini-c"],"execute":["antigravity/gemini-d"]}}`)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	never := func(string) (bool, string) { return false, "no API key" }
	if err := preflightStages(t.Context(), cfg, "", never, true); err != nil {
		t.Fatalf("agy available err = %v, want nil", err)
	}
	var stageErr *ErrStageModel
	if err := preflightStages(t.Context(), cfg, "", never, false); !errors.As(err, &stageErr) {
		t.Fatalf("agy unavailable err = %v, want ErrStageModel", err)
	}
}

func TestCompositeRunnableExplainsAMissingAgyRuntime(t *testing.T) {
	api := func(model string) (bool, string) {
		if strings.HasPrefix(model, "fake/") {
			return true, ""
		}
		return false, "no API key"
	}
	without := compositeRunnable(api, workflow.DriverAPI, nil)
	if ok, reason := without("antigravity/x"); ok || reason != "the agy CLI is not available, so antigravity models cannot run" {
		t.Fatalf("antigravity without agy = %v, %q", ok, reason)
	}
	if ok, reason := without("fake/m"); !ok || reason != "" {
		t.Fatalf("provider model = %v, %q", ok, reason)
	}
	with := compositeRunnable(api, workflow.DriverAPI, AgyDriver(""))
	if ok, reason := with("antigravity/x"); !ok || reason != "" {
		t.Fatalf("antigravity with agy = %v, %q", ok, reason)
	}
	primaryAgy := compositeRunnable(api, workflow.DriverAgy, nil)
	if ok, reason := primaryAgy("gemini-x"); !ok || reason != "" {
		t.Fatalf("bare agy model = %v, %q", ok, reason)
	}
}

func TestCompanionPrepareSkipsPreflight(t *testing.T) {
	doc := []byte(`{"stages":{"design":["ollama-cloud/glm-5"]},"roles":{"primary":["openai/gpt-5"]}}`)
	load := func() (modelconfig.Config, error) {
		return modelconfig.Parse(doc, nil)
	}
	env := DriverEnv{RunID: "run-1", AgentDir: t.TempDir(), ModelConfig: load}
	env.Companion = true
	if _, err := APIDriver(APIOptions{}).Prepare(t.Context(), env); err != nil {
		t.Fatalf("companion prepare err = %v, want nil", err)
	}
}
