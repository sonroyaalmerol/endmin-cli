package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

type companionFixture struct {
	*hostFixture
	companion *acptest.Host
	starts    *atomic.Int32
}

func newCompanionFixture(t *testing.T, primary string, startErr error, mutate func(*Options)) *companionFixture {
	t.Helper()
	companion := acptest.NewHost()
	starts := &atomic.Int32{}
	companionDriver := DriverAPI
	if driverKind(primary) == kindAPI {
		companionDriver = DriverAgy
	}
	fx := newFixture(t, func(opts *Options) {
		opts.Driver = primary
		opts.Companion = &CompanionRuntime{
			Driver: companionDriver,
			Start: func(context.Context) (*agent.Runtime, *agyagent.Profile, error) {
				starts.Add(1)
				if startErr != nil {
					return nil, nil, startErr
				}
				rt, err := agent.New(t.Context(), agent.Options{Starter: companion.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
				if err != nil {
					return nil, nil, err
				}
				t.Cleanup(func() {
					closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := rt.Close(closeCtx); err != nil {
						t.Error(err)
					}
				})
				return rt, nil, nil
			},
		}
		if mutate != nil {
			mutate(opts)
		}
	})
	return &companionFixture{hostFixture: fx, companion: companion, starts: starts}
}

func companionStageConfig(stage string, list []string) func() (endmin.ModelConfig, error) {
	return stageModelConfig(map[string][]string{stage: list}, []string{"antigravity/gemini-4-neon-high"})
}

func sessionDrivers(log *eventLog) []string {
	log.mu.Lock()
	defer log.mu.Unlock()
	out := make([]string, 0, 4)
	for _, event := range log.events {
		if event.Type != EventSessionStart {
			continue
		}
		if data, ok := event.Data.(stageData); ok {
			out = append(out, data.Driver)
		}
	}
	return out
}

func TestStageStartsOnTheCompanionRuntime(t *testing.T) {
	var log eventLog
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"ollama-cloud/m", "antigravity/x"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.starts.Load(); got != 1 {
		t.Fatalf("companion starts = %d, want 1", got)
	}
	expectModel(t, f.host, "ollama-cloud/m", "research")
	companion := f.companion.Fake()
	if companion == nil {
		t.Fatal("the companion runtime did not start")
	}
	if got := len(companion.NewSessions()); got != 1 {
		t.Fatalf("companion sessions = %d, want 1", got)
	}
	if got := sessionDrivers(&log); len(got) == 0 || got[len(got)-1] != DriverAPI {
		t.Fatalf("stage drivers = %v, want the last stage on api", got)
	}
}

func TestCompanionStartIsRaceFree(t *testing.T) {
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"ollama-cloud/m"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
			t.Error(err)
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 50 {
				_ = f.host.ActiveRuntime()
				_ = f.host.profileFor(f.host.SessionID())
				_ = f.host.State()
			}
		})
	}
	wg.Wait()
	if got := f.starts.Load(); got != 1 {
		t.Fatalf("companion starts = %d, want 1", got)
	}
	expectModel(t, f.host, "ollama-cloud/m", "research")
}

func TestAgyStageNeverStartsTheCompanion(t *testing.T) {
	var log eventLog
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"antigravity/x"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.starts.Load(); got != 0 {
		t.Fatalf("companion starts = %d, want 0", got)
	}
	expectModel(t, f.host, "x", "research")
	if got := sessionDrivers(&log); len(got) == 0 || got[len(got)-1] != DriverAgy {
		t.Fatalf("stage drivers = %v, want agy", got)
	}
}

func TestStageStartFailureCrossesDrivers(t *testing.T) {
	var log eventLog
	f := newCompanionFixture(t, DriverAgy, errors.New("the api runtime could not start"), func(opts *Options) {
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"ollama-cloud/m", "antigravity/x"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.starts.Load(); got != 1 {
		t.Fatalf("companion starts = %d, want 1", got)
	}
	expectModel(t, f.host, "x", "research")
	log.find(t, "Research: skipped ollama-cloud/m — session start failed")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if got := f.starts.Load(); got != 1 {
		t.Fatalf("companion starts = %d, want the error to be cached", got)
	}
}

func TestNoCompanionDropsProviderKeys(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Driver = DriverAgy
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"ollama-cloud/m", "antigravity/x"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	list := f.host.stageList(endmin.StageResearch, true)
	if len(list) != 1 || list[0] != "x" {
		t.Fatalf("stage list = %v, want [x]", list)
	}
}

func TestCompanionSessionSkipsTheAgyProfileBranch(t *testing.T) {
	var log eventLog
	logFile := filepath.Join(t.TempDir(), "acp.log")
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.AgentProfile = &agyagent.Profile{Name: agyagent.AgentName, LogFile: logFile}
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"ollama-cloud/m"})
	})
	f.host.fallbackWait = time.Millisecond
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "ollama-cloud/m", "research")
	call := acp.ToolCallUpdate{ToolCallID: "call-native", Name: "run_command", Kind: acp.ToolKindExecute, Status: acp.ToolStatusInProgress}
	f.host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: f.host.SessionID(), Data: call})
	if got := log.count(EventAgentFallback); got != 0 {
		t.Fatalf("agent_fallback events = %d, want none for the api companion", got)
	}
}

func TestCompanionStartRejectsAnUnconfiguredRuntime(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	_, err := f.host.runtimeFor(t.Context(), kindAPI)
	if !errors.Is(err, ErrNoRuntime) {
		t.Fatalf("error = %v, want ErrNoRuntime", err)
	}
	if !strings.Contains(err.Error(), "no api runtime is configured") {
		t.Fatalf("error = %q, want plain language", err.Error())
	}
}

func TestTurnFailoverCrossesToTheCompanion(t *testing.T) {
	var log eventLog
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"antigravity/gemini-4-neon-high", "ollama-cloud/m"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"resource_exhausted: quota exceeded"}})
	spec := stageSpec(t, endmin.StageResearch)
	spec.Send = &ports.SendSpec{Text: "begin the research"}
	if _, err := f.host.NewSession(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool {
		companion := f.companion.Fake()
		return companion != nil && len(companion.Prompts()) > 0 && f.host.IsIdle()
	}, "the companion prompt")
	prompts := acptest.PromptTexts(f.companion.Fake().Prompts())
	want := "begin the research\n\n" + continuationPrompt
	if len(prompts) != 1 || prompts[0] != want {
		t.Fatalf("companion prompts = %q, want %q", prompts, want)
	}
	expectModel(t, f.host, "ollama-cloud/m", "research")
	if got := sessionDrivers(&log); len(got) == 0 || got[len(got)-1] != DriverAPI {
		t.Fatalf("stage drivers = %v, want the switch on api", got)
	}
	log.find(t, "Research: switching gemini-4-neon-high → ollama-cloud/m (quota exhausted; moving to the api driver)")
	if got := f.host.LastAssistantStop(); got != "stop" {
		t.Fatalf("last stop = %q, want the retry to succeed", got)
	}
}

func TestApiFallbacksCrossToTheAgyDriver(t *testing.T) {
	var log eventLog
	f := newCompanionFixture(t, DriverAPI, nil, func(opts *Options) {
		opts.Events = log.sink
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"fake/y", "antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"resource_exhausted: quota exceeded"}, AdvertiseFallbacks: true})
	spec := stageSpec(t, endmin.StageResearch)
	spec.Send = &ports.SendSpec{Text: "begin the research"}
	if _, err := f.host.NewSession(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool {
		companion := f.companion.Fake()
		return companion != nil && len(companion.Prompts()) > 0 && f.host.IsIdle()
	}, "the agy companion prompt")
	set := false
	for _, call := range f.fake.ConfigCalls() {
		if call.ConfigID != ModelConfigFallbacks {
			continue
		}
		set = true
		if strings.Contains(call.Value, "gemini") {
			t.Fatalf("api fallbacks = %s, want no agy ids", call.Value)
		}
	}
	if !set {
		t.Fatal("the api session received no fallbacks config")
	}
	prompts := acptest.PromptTexts(f.companion.Fake().Prompts())
	want := "begin the research\n\n" + continuationPrompt
	if len(prompts) != 1 || prompts[0] != want {
		t.Fatalf("agy prompts = %q, want %q", prompts, want)
	}
	expectModel(t, f.host, "gemini-4-neon-high", "research")
	if got := sessionDrivers(&log); len(got) == 0 || got[len(got)-1] != DriverAgy {
		t.Fatalf("stage drivers = %v, want the switch on agy", got)
	}
	log.find(t, "switching fake/y → gemini-4-neon-high (quota exhausted; moving to the agy driver)")
}

func TestCrossKindPinSwitchesOnTheNextTurn(t *testing.T) {
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "gemini-4-neon-high", "research")
	if !f.host.PinModel("ollama-cloud/m") {
		t.Fatal("PinModel failed")
	}
	for _, call := range f.fake.ModelCalls() {
		if call.ModelID == "ollama-cloud/m" {
			t.Fatalf("agy model calls = %+v, want the cross-kind pin to wait", f.fake.ModelCalls())
		}
	}
	f.host.SendUserMessage("keep going", endmin.SendOpts{})
	acptest.WaitFor(t, 10*time.Second, func() bool {
		companion := f.companion.Fake()
		return companion != nil && len(companion.Prompts()) > 0 && f.host.IsIdle()
	}, "the switched prompt")
	expectModel(t, f.host, "ollama-cloud/m", "switch")
	prompts := acptest.PromptTexts(f.companion.Fake().Prompts())
	if len(prompts) != 1 || prompts[0] != "keep going" {
		t.Fatalf("companion prompts = %q, want the queued text", prompts)
	}
}

func TestSameKindPinUsesSetModel(t *testing.T) {
	f := newCompanionFixture(t, DriverAgy, nil, func(opts *Options) {
		opts.Runnable = func(string) (bool, string) { return true, "" }
		opts.ModelConfig = companionStageConfig(modelconfig.StageResearch, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	if !f.host.PinModel("gemini-4-neon-low") {
		t.Fatal("PinModel failed")
	}
	calls := f.fake.ModelCalls()
	if len(calls) == 0 || calls[len(calls)-1].ModelID != "gemini-4-neon-low" {
		t.Fatalf("model calls = %+v, want the same-kind pin applied", calls)
	}
	expectModel(t, f.host, "gemini-4-neon-low", "pin")
}
