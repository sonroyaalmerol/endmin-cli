package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func companionStore(t *testing.T) *settings.Store {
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
	doc := []byte(`{"providers":{"fake":{"baseURL":"http://127.0.0.1:1/v1","apiKeyEnv":"FAKE_API_KEY"}},"stages":{"research":["antigravity/x"],"design":["fake/m"]},"roles":{"primary":["fake/m"]}}`)
	if err := store.SetModelConfig(doc); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret("provider/fake", "test-key"); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestCompanionStartsLazilyAndStreamsEvents(t *testing.T) {
	primaryHost := acptest.NewHost()
	primaryHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	companionHost := acptest.NewHost()
	companionHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	var prepares atomic.Int32
	primary := companionDriver{name: "agy", cfg: DriverConfig{Starter: primaryHost.Starter(), ProviderName: workflow.ProviderName}}
	companion := companionDriver{name: "api", cfg: DriverConfig{Starter: companionHost.Starter(), ProviderName: "API"}, prepare: &prepares}
	dir := t.TempDir()
	c, err := New(
		WithAgentDir(dir),
		WithSettings(companionStore(t)),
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
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 20*time.Second, func() bool {
		return primaryHost.Fake() != nil && len(primaryHost.Fake().Prompts()) > 0 && run.State().Status == StatusIdle
	}, "the primary turn")
	if prepares.Load() != 0 || companionHost.Fake() != nil {
		t.Fatalf("companion prepared %d times before a provider stage", prepares.Load())
	}
	sub := run.Subscribe()
	t.Cleanup(sub.Unsubscribe)
	marker, err := json.Marshal(map[string]any{"id": "run-abc123", "stage": endmin.StageDesign})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.host.NewSession(context.Background(), endmin.NewSessionSpec{Entries: []endmin.Entry{{Type: endmin.MarkerType, Data: marker}}}); err != nil {
		t.Fatal(err)
	}
	if got := prepares.Load(); got != 1 {
		t.Fatalf("companion prepares = %d, want 1", got)
	}
	fake := companionHost.Fake()
	if fake == nil {
		t.Fatal("the companion runtime did not start")
	}
	if got := len(fake.NewSessions()); got != 1 {
		t.Fatalf("companion sessions = %d, want 1", got)
	}
	sessionID := run.host.SessionID()
	if err := run.FollowUp(context.Background(), "continue the stage"); err != nil {
		t.Fatal(err)
	}
	event := acptest.WaitEvent(t, sub.Events(), 20*time.Second, "the companion turn end", func(event Event) string { return event.Type }, func(event Event) bool {
		return event.Type == "turn_end" && event.SessionID == sessionID
	})
	if event.RunID != run.ID() {
		t.Fatalf("event run id = %q, want %q", event.RunID, run.ID())
	}
	if len(run.companion.Sessions()) != 1 {
		t.Fatalf("companion sessions = %d, want 1 before close", len(run.companion.Sessions()))
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(run.companion.Sessions()); got != 0 {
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
