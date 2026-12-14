package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const failoverRunID = "run-abcdef"

func stageModelConfig(stages map[string][]string, primary []string) func() (endmin.ModelConfig, error) {
	return func() (endmin.ModelConfig, error) {
		return endmin.ModelConfig{
			Roles:  map[role.Role][]string{role.Primary: primary},
			Stages: stages,
		}, nil
	}
}

func stageSpec(t *testing.T, stage int) endmin.NewSessionSpec {
	t.Helper()
	data, err := json.Marshal(map[string]any{"id": failoverRunID, "stage": stage})
	if err != nil {
		t.Fatal(err)
	}
	return endmin.NewSessionSpec{Entries: []endmin.Entry{{Type: endmin.MarkerType, Data: data}}}
}

func expectModel(t *testing.T, host *Host, want, what string) {
	t.Helper()
	if got := host.State().Model; got != want {
		t.Fatalf("%s model = %q, want %q", what, got, want)
	}
}

func TestNewSessionSkipsAKeylessModel(t *testing.T) {
	log := &eventLog{}
	runnable := func(model string) (bool, string) {
		if model == "zai/missing" {
			return false, "no API key (Settings → Providers → Z.ai)"
		}
		return true, ""
	}
	f := newFixture(t, func(opts *Options) {
		opts.Runnable = runnable
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageDesign: {"zai/missing", "zai/working"},
		}, []string{"zai/working"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "zai/working", "design")
	log.find(t, "Design: skipped zai/missing — no API key (Settings → Providers → Z.ai)")
}

func TestNewSessionUsesTheStageList(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-low"},
			modelconfig.StageDesign:   {"antigravity/gemini-4-neon-high"},
			modelconfig.StageExecute:  {"antigravity/gemini-4-neon-low"},
		}, []string{"antigravity/gemini-4-carbon"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	tests := []struct {
		stage int
		want  string
	}{
		{endmin.StageResearch, "antigravity/gemini-4-neon-low"},
		{endmin.StageDesign, "antigravity/gemini-4-neon-high"},
		{endmin.StagePlan, "antigravity/gemini-4-carbon"},
		{endmin.StageExecute, "antigravity/gemini-4-neon-low"},
	}
	for _, tt := range tests {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, tt.stage)); err != nil {
			t.Fatalf("stage %d: %v", tt.stage, err)
		}
		expectModel(t, f.host, tt.want, fmt.Sprintf("stage %d", tt.stage))
	}
}

func TestNewSessionWalksPastARejectedStart(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-ghost", "antigravity/gemini-4-neon-low"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, RejectModels: []string{"antigravity/gemini-4-ghost"}})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-low", "research")
	log.find(t, "Research: skipped antigravity/gemini-4-ghost — session start failed")
}

func TestNewSessionExhaustsTheStageList(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-low"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, NewSessionErr: "session start failed", NewSessionFail: 2})
	_, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch))
	if err == nil {
		t.Fatal("NewSession succeeded on an exhausted list")
	}
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("error = %v, want an ExhaustedError", err)
	}
	if exhausted.Slot != "Research" || len(exhausted.Attempts) != 2 {
		t.Fatalf("exhausted = %+v", exhausted)
	}
	if !strings.Contains(err.Error(), "Research: all models exhausted") || !strings.Contains(err.Error(), "session start failed") {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestTurnFailoverRepromptsOnTheNextModel(t *testing.T) {
	var once sync.Once
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-low"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"resource_exhausted: quota exceeded"},
		PromptHook: func(context.Context, acp.PromptParams) {
			once.Do(func() { f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond}) })
		},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", endmin.SendOpts{})
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the failed prompt and the retry")
	prompts := acptest.PromptTexts(f.fake.Prompts())
	if prompts[1] != "continue the research" {
		t.Fatalf("retry prompt = %q, want the original text", prompts[1])
	}
	if got := f.host.State().Model; got != "antigravity/gemini-4-neon-low" {
		t.Fatalf("model = %q, want the fallback", got)
	}
	if got := f.host.LastAssistantStop(); got != "stop" {
		t.Fatalf("last stop = %q, want the retry to succeed", got)
	}
	log.find(t, "Research: switching antigravity/gemini-4-neon-high → antigravity/gemini-4-neon-low (quota exhausted)")
}

func TestTurnFailoverStopsWhenTheListIsExhausted(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-low"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"resource_exhausted: quota exceeded"},
	})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	f.host.SendUserMessage("continue the research", endmin.SendOpts{})
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 2 && f.host.IsIdle() }, "the retry")
	acptest.WaitFor(t, 5*time.Second, func() bool {
		for _, notice := range log.notices() {
			if strings.Contains(notice, "switching antigravity/gemini-4-neon-high → antigravity/gemini-4-neon-low") {
				return true
			}
		}
		return false
	}, "the switch notice")
	time.Sleep(100 * time.Millisecond)
	if got := len(f.fake.Prompts()); got != 2 {
		t.Fatalf("prompts = %d, want one retry only", got)
	}
	if got := f.host.LastAssistantStop(); got != endmin.StopReasonError {
		t.Fatalf("last stop = %q, want the final error", got)
	}
}

func TestPinSurvivesStagesAndEngineSetModelDoesNotPin(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageDesign: {"antigravity/gemini-4-neon-high"},
			modelconfig.StagePlan:   {"antigravity/gemini-4-neon-high"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StagePlan)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "plan")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "design")
	if !f.host.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: "gemini-4-neon-low"}) {
		t.Fatal("SetModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StagePlan)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "plan")
}

func TestExplicitModelPinLeadsEveryStage(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Pin = "antigravity/gemini-4-carbon"
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-low"},
			modelconfig.StageDesign:   {"antigravity/gemini-4-neon-high"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	for _, stage := range []int{endmin.StageResearch, endmin.StageDesign} {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
		expectModel(t, f.host, "antigravity/gemini-4-carbon", "stage")
	}
}

func TestDefaultModelDoesNotPin(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Model = "antigravity/gemini-4-carbon"
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-low"},
			modelconfig.StageDesign:   {"antigravity/gemini-4-neon-high"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	stages := map[int]string{
		endmin.StageResearch: "antigravity/gemini-4-neon-low",
		endmin.StageDesign:   "antigravity/gemini-4-neon-high",
	}
	for _, stage := range []int{endmin.StageResearch, endmin.StageDesign} {
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, stage)); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
		expectModel(t, f.host, stages[stage], "stage")
	}
}

func TestStageStartAnnouncesTheModelBeforeTheSession(t *testing.T) {
	log := &eventLog{}
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-low"},
			modelconfig.StageDesign:   {"antigravity/gemini-4-neon-high"},
		}, []string{"antigravity/gemini-4-carbon"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	for _, tt := range []struct {
		stage int
		want  string
	}{
		{endmin.StageResearch, "antigravity/gemini-4-neon-low"},
		{endmin.StageDesign, "antigravity/gemini-4-neon-high"},
	} {
		log.mu.Lock()
		log.events = nil
		log.mu.Unlock()
		if _, err := f.host.NewSession(t.Context(), stageSpec(t, tt.stage)); err != nil {
			t.Fatalf("stage %d: %v", tt.stage, err)
		}
		log.mu.Lock()
		events := append([]Event(nil), log.events...)
		log.mu.Unlock()
		modelAt, startAt := -1, -1
		model := ""
		for i, event := range events {
			switch event.Type {
			case EventModelUpdate:
				modelAt = i
				if data, ok := event.Data.(map[string]any); ok {
					model, _ = data["model"].(string)
				}
			case EventSessionStart:
				startAt = i
			}
		}
		if modelAt < 0 || startAt < 0 {
			t.Fatalf("stage %d: events = %#v", tt.stage, events)
		}
		if modelAt > startAt {
			t.Fatalf("stage %d: model_update at %d after session_start at %d", tt.stage, modelAt, startAt)
		}
		if model != tt.want {
			t.Fatalf("stage %d: announced model = %q, want %q", tt.stage, model, tt.want)
		}
	}
}

func TestUnpinRestoresStageList(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageResearch: {"antigravity/gemini-4-neon-low"},
			modelconfig.StageDesign:   {"antigravity/gemini-4-neon-high"},
		}, []string{"antigravity/gemini-4-neon-high"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/gemini-4-carbon") {
		t.Fatal("PinModel failed")
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageResearch)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-carbon", "pinned stage")
	f.host.UnpinModel()
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, f.host, "antigravity/gemini-4-neon-high", "unpinned stage")
}

func TestStageListWithoutAConfigKeepsTheDesiredModel(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if list := f.host.stageList(endmin.StageDesign, true); len(list) != 0 {
		t.Fatalf("stage list = %v, want empty without a config", list)
	}
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	if got := f.host.State().Model; got == "" {
		t.Fatal("the session has no model")
	}
}

func TestAntigravityPinKeepsCanonicalPrefix(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.ModelConfig = stageModelConfig(map[string][]string{
			modelconfig.StageDesign: {"antigravity/a", "antigravity/b"},
		}, []string{"antigravity/a"})
	})
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if !f.host.PinModel("antigravity/a") {
		t.Fatal("PinModel failed")
	}
	list := f.host.stageList(endmin.StageDesign, true)
	if len(list) != 2 || list[0] != "antigravity/a" || list[1] != "antigravity/b" {
		t.Fatalf("stage list = %v, want [antigravity/a antigravity/b]", list)
	}
}
