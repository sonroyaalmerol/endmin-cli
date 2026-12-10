package router

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestDecideStageFollowsThePolicyTable(t *testing.T) {
	th := modelconfig.DefaultPrimaryRouter().Thresholds()
	plan := workflow.StagePlan
	cases := []struct {
		name string
		th   modelconfig.Thresholds
		v    Verdict
		live bool
		cur  int
		want Action
	}{
		{"follow-up wins", th, Verdict{F: 0.4, S: "e", SP: 1}, true, plan, Action{}},
		{"follow-up below the floor", th, Verdict{F: 0.39, S: "e", SP: 1}, true, plan, Action{Kind: ActionJump, Stage: workflow.StageExecute}},
		{"live jump to execute", th, Verdict{F: 0.1, S: "e", SP: 0.9}, true, plan, Action{Kind: ActionJump, Stage: workflow.StageExecute}},
		{"live jump below the stage threshold despite enough work", th, Verdict{F: 0.1, S: "e", SP: 0.8, Work: 0.95}, true, plan, Action{}},
		{"live jump back to research", th, Verdict{F: 0.1, S: "r", SP: 0.85}, true, plan, Action{Kind: ActionJump, Stage: workflow.StageResearch}},
		{"live jump to the current stage", th, Verdict{F: 0.1, S: "p", SP: 0.99}, true, plan, Action{}},
		{"stage switch disabled", modelconfig.Thresholds{Followup: th.Followup, Stage: th.Stage, Start: th.Start, Veto: th.Veto, StageSwitch: false, TimeoutMs: th.TimeoutMs}, Verdict{F: 0.1, S: "e", SP: 0.99}, true, plan, Action{}},
		{"none inside a workflow", th, Verdict{F: 0.1, S: "n", SP: 0.99}, true, plan, Action{}},
		{"unknown stage", th, Verdict{F: 0.1, S: "x", SP: 0.99}, false, -1, Action{}},
		{"start at research", th, Verdict{F: 0.1, S: "r", SP: 0.75, Work: 0.75}, false, -1, Action{Kind: ActionStart, Stage: workflow.StageResearch}},
		{"start at plan", th, Verdict{F: 0.1, S: "p", SP: 0.7, Work: 0.7}, false, -1, Action{Kind: ActionStart, Stage: workflow.StagePlan}},
		{"start via work above the threshold", th, Verdict{F: 0.1, S: "r", SP: 0.5, Work: 0.75}, false, -1, Action{Kind: ActionStart, Stage: workflow.StageResearch}},
		{"start below the threshold", th, Verdict{F: 0.1, S: "d", SP: 0.69, Work: 0.69}, false, -1, Action{}},
		{"work below the threshold", th, Verdict{F: 0.1, S: "p", SP: 0.9, Work: 0.6}, false, -1, Action{}},
		{"veto", th, Verdict{F: 0.1, S: "n", SP: 0.9}, false, -1, Action{Kind: ActionVeto}},
		{"veto below the threshold", th, Verdict{F: 0.1, S: "n", SP: 0.79}, false, -1, Action{}},
		{"missing confidence never acts", th, Verdict{F: 0.1, S: "e"}, true, plan, Action{}},
		{"missing confidence outside a workflow", th, Verdict{F: 0.1, S: "e"}, false, -1, Action{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideStage(tc.th, tc.v, tc.live, tc.cur); got != tc.want {
				t.Fatalf("DecideStage(%+v) = %+v, want %+v", tc.v, got, tc.want)
			}
		})
	}
	if verdictStages["r"] != workflow.StageResearch || verdictStages["d"] != workflow.StageDesign || verdictStages["p"] != workflow.StagePlan || verdictStages["e"] != workflow.StageExecute {
		t.Fatalf("verdict stages must map onto the workflow stages: %v", verdictStages)
	}
}

func TestVerdictRequestsAJudgementOfThePromptAlone(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"f":0.1,"s":"e","sp":0.9}`)
	classifier := NewClassifier()
	prompt := "Change the retry delay to 45 seconds and update the scheduler tests."

	v, source, err := classifier.Verdict(context.Background(), models, cfg, prompt, true)
	if err != nil || source != SourceClassifier || v != (Verdict{F: 0.1, S: "e", SP: 0.9, Work: 0.9}) {
		t.Fatalf("verdict = %+v %q %v", v, source, err)
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(models.calls))
	}
	req := models.calls[0]
	if req.MaxTokens != 30 || req.CacheRetention != "short" || req.Reasoning != "" {
		t.Fatalf("request limits = %+v", req)
	}
	if req.SystemPrompt != VerdictSystemPrompt || len(VerdictSystemPrompt) > 900 {
		t.Fatalf("system prompt = %q (%d chars), want the static prompt within 900 chars", req.SystemPrompt, len(VerdictSystemPrompt))
	}
	if req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
		t.Fatalf("model = %+v, want the configured decider", req.Model)
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Timestamp == 0 || req.Messages[0].Content != prompt {
		t.Fatalf("the user message must be the prompt alone: %+v", req.Messages)
	}

	long := strings.Repeat("Detail ", 600) + "the very end of the request"
	if _, _, err := classifier.Verdict(context.Background(), models, cfg, long, true); err != nil {
		t.Fatal(err)
	}
	if body := models.calls[1].Messages[0].Content; len([]rune(body)) > cfg.MaxClassifyChars || !strings.HasSuffix(body, "the very end of the request") {
		t.Fatalf("long prompts must keep the head and the tail: %d runes", len([]rune(body)))
	}
	if _, ok := classifier.lookup(cacheKey(cfg, "", prompt)); ok {
		t.Fatal("verdicts must not share the classification cache")
	}
}

func TestVerdictClampsMaxTokensToTheDeciderLimit(t *testing.T) {
	cfg := testRouter()
	for _, tc := range []struct {
		name string
		info func(provider, id string) (ports.ModelInfo, bool)
		want int
	}{
		{"no info", nil, 30},
		{"smaller limit", func(string, string) (ports.ModelInfo, bool) { return ports.ModelInfo{MaxTokens: 8}, true }, 8},
		{"larger limit", func(string, string) (ports.ModelInfo, bool) { return ports.ModelInfo{MaxTokens: 100000}, true }, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := newScripted(`{"f":0.1,"s":"e","sp":0.9}`)
			models.InfoFn = tc.info
			if _, source, err := NewClassifier().Verdict(context.Background(), models, cfg, "Change the retry delay.", true); err != nil || source != SourceClassifier {
				t.Fatalf("verdict = %q %v", source, err)
			}
			if got := models.calls[0].MaxTokens; got != tc.want {
				t.Fatalf("maxTokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestVerdictCachesAcrossStagesAndWhitespace(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"f":0.2,"s":"r","sp":0.8}`)
	classifier := NewClassifier()
	ctx := context.Background()
	if _, source, err := classifier.Verdict(ctx, models, cfg, "Audit the retry module", true); err != nil || source != SourceClassifier {
		t.Fatalf("first = %q %v", source, err)
	}
	if _, source, err := classifier.Verdict(ctx, models, cfg, "  Audit\tthe\n\nretry module  ", true); err != nil || source != SourceCache {
		t.Fatalf("second = %q %v, want cache", source, err)
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(models.calls))
	}
	fresh := NewClassifier()
	if _, source, err := fresh.Verdict(ctx, models, cfg, "Audit the retry module", true); err != nil || source != SourceClassifier {
		t.Fatalf("a fresh classifier must ask again: %q %v", source, err)
	}
	if len(models.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(models.calls))
	}
}

func TestVerdictCacheIsNamespacedByDeciderAndMode(t *testing.T) {
	ctx := context.Background()
	classifier := NewClassifier()
	prompt := "Change the retry delay to 45 seconds and update the scheduler tests."
	chat := newScripted(`{"f":0.1,"s":"e","sp":0.9}`)
	decisioner := newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
		verdictFollowupQuestion: {Type: questionBool, Probability: 0.3},
		verdictStageQuestion:    choice("execute", map[string]float64{"execute": 0.9}, 0.9),
	}})
	cfg := testRouter()
	if _, source, err := classifier.Verdict(ctx, chat, cfg, prompt, true); err != nil || source != SourceClassifier || len(chat.calls) != 1 {
		t.Fatalf("first = %q %v after %d calls", source, err, len(chat.calls))
	}
	other := cfg
	other.Decider = "zai/glm-5.4"
	if _, source, err := classifier.Verdict(ctx, chat, other, prompt, true); err != nil || source != SourceClassifier || len(chat.calls) != 2 {
		t.Fatalf("another decider must be asked again: %q %v after %d calls", source, err, len(chat.calls))
	}
	spelled := cfg
	spelled.DeciderMode = modelconfig.DeciderModeComplete
	if _, source, err := classifier.Verdict(ctx, chat, spelled, prompt, true); err != nil || source != SourceCache || len(chat.calls) != 2 {
		t.Fatalf("the default mode is complete, so it must hit the cache: %q %v after %d calls", source, err, len(chat.calls))
	}
	classify := classifyRouter()
	if _, source, err := classifier.Verdict(ctx, decisioner, classify, prompt, true); err != nil || source != SourceClassifier || len(decisioner.calls) != 1 {
		t.Fatalf("classify mode must not reuse a complete-mode verdict: %q %v after %d calls", source, err, len(decisioner.calls))
	}
	if v, source, err := classifier.Verdict(ctx, decisioner, classify, "  Change\tthe\n\nretry delay to 45 seconds and update the scheduler tests.  ", true); err != nil || source != SourceCache || v != (Verdict{F: 0.3, S: "e", SP: 0.9, Work: 0.9}) {
		t.Fatalf("the same decider and mode must hit the cache: %+v %q %v", v, source, err)
	}
	if len(classifier.verdicts) != 3 {
		t.Fatalf("verdict cache = %d entries, want 3 (complete, other decider, classify)", len(classifier.verdicts))
	}
}

func TestVerdictParsesLenientlyAndClamps(t *testing.T) {
	cfg := testRouter()
	cases := map[string]struct {
		reply string
		want  Verdict
	}{
		"missing f":       {`{"s":"n","sp":0.75}`, Verdict{F: 1, S: "n", SP: 0.75, Work: 0.25}},
		"missing sp":      {`{"f":0.1,"s":"e"}`, Verdict{F: 0.1, S: "e", SP: 0}},
		"full stage name": {`{"f":0.1,"s":"execute","sp":0.9}`, Verdict{F: 0.1, S: "e", SP: 0.9, Work: 0.9}},
		"clamped":         {`{"f":-0.5,"s":"research","sp":1.7}`, Verdict{F: 0, S: "r", SP: 1, Work: 1}},
		"prose":           {"Sure: {\"f\":0.3,\"s\":\"d\",\"sp\":0.6} done", Verdict{F: 0.3, S: "d", SP: 0.6, Work: 0.6}},
		"unknown stage":   {`{"f":0.1,"s":"x","sp":0.9}`, Verdict{F: 0.1, S: "x", SP: 0.9}},
		"no stage":        {`{"f":0.1}`, Verdict{F: 0.1, S: "", SP: 0}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v, source, err := NewClassifier().Verdict(context.Background(), newScripted(tc.reply), cfg, "Plan the migration", true)
			if err != nil || source != SourceClassifier {
				t.Fatalf("verdict = %+v %q %v", v, source, err)
			}
			if v != tc.want {
				t.Fatalf("verdict = %+v, want %+v", v, tc.want)
			}
		})
	}
}

func TestVerdictErrorsNeverCache(t *testing.T) {
	cfg := testRouter()
	ctx := context.Background()
	replies := map[string]func(int, ports.CompleteRequest) (ports.CompleteResponse, error){
		"not json": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) { return textReply("execute"), nil },
		"truncated json": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"f":0.1,"s":"e"`), nil
		},
		"wrong types": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"f":"low","s":"e","sp":0.9}`), nil
		},
		"array": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) { return textReply(`["e"]`), nil },
		"empty content": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "stop"}, nil
		},
		"stop reason err": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "error", ErrorMessage: "429", Content: []ports.ContentBlock{{Type: "text", Text: `{"f":0.1,"s":"e","sp":0.9}`}}}, nil
		},
		"transport error": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{}, errors.New("adapter is gone")
		},
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			models := newScripted("")
			models.reply = reply
			classifier := NewClassifier()
			for i := range 2 {
				v, source, err := classifier.Verdict(ctx, models, cfg, "Change the retry delay", true)
				if err == nil || source != SourceFallback || v != (Verdict{}) {
					t.Fatalf("attempt %d = %+v %q %v, want an error and no verdict", i, v, source, err)
				}
			}
			if len(models.calls) != 2 {
				t.Fatalf("calls = %d, want 2 (errors are not cached)", len(models.calls))
			}
		})
	}

	missing := newScripted(`{"f":0.1,"s":"e","sp":0.9}`)
	missing.findOK = false
	classifier := NewClassifier()
	if _, source, err := classifier.Verdict(ctx, missing, cfg, "Change the retry delay", false); !errors.Is(err, ErrDeciderUnavailable) || source != SourceFallback || len(missing.calls) != 0 {
		t.Fatalf("a decider that is not ready must fail without a call: %q %v", source, err)
	}
	if _, _, err := classifier.Verdict(ctx, nil, cfg, "Change the retry delay", true); !errors.Is(err, ErrDeciderUnavailable) {
		t.Fatalf("nil models must fail: %v", err)
	}
	keyless := testRouter()
	keyless.Decider = "no-provider-slash"
	if _, _, err := classifier.Verdict(ctx, newScripted(`{"f":0.1}`), keyless, "Change the retry delay", true); !errors.Is(err, ErrDeciderUnavailable) {
		t.Fatalf("a decider without a provider must fail: %v", err)
	}
}

func TestVerdictHonoursTheTimeoutAndRecovers(t *testing.T) {
	cfg := testRouter()
	cfg.Primary = &modelconfig.PrimaryRouter{Enabled: true, TimeoutMs: 200}
	slow := newScripted("")
	slow.CompleteFn = func(ctx context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		slow.calls = append(slow.calls, req)
		<-ctx.Done()
		return ports.CompleteResponse{}, ctx.Err()
	}
	started := time.Now()
	_, source, err := NewClassifier().Verdict(context.Background(), slow, cfg, "Change the retry delay", true)
	if err == nil || source != SourceFallback || time.Since(started) < 200*time.Millisecond {
		t.Fatalf("a stuck decider must fail after the timeout: %q %v after %v", source, err, time.Since(started))
	}
	if len(slow.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(slow.calls))
	}

	plain := testRouter()
	zero := modelconfig.Router{}
	if verdictTimeout(plain) != 2500*time.Millisecond || verdictTimeout(zero) != 2500*time.Millisecond || verdictTimeout(cfg) != 200*time.Millisecond {
		t.Fatal("the timeout must default to 2500 ms and follow primary.timeoutMs")
	}
}

func TestVerdictCacheIsBoundedSeparately(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"f":0.1,"s":"n","sp":0.5}`)
	classifier := NewClassifier()
	ctx := context.Background()
	for i := range cacheEntries + 1 {
		if _, source, err := classifier.Verdict(ctx, models, cfg, "Request number "+strings.Repeat("x", i), true); err != nil || source != SourceClassifier {
			t.Fatalf("fill %d: %q %v", i, source, err)
		}
	}
	if len(classifier.verdictOrder) != cacheEntries || len(classifier.verdicts) != cacheEntries || len(classifier.order) != 0 {
		t.Fatalf("verdict cache = %d entries, classifications = %d", len(classifier.verdictOrder), len(classifier.order))
	}
	if _, source, err := classifier.Verdict(ctx, models, cfg, "Request number "+strings.Repeat("x", 1), true); err != nil || source != SourceCache {
		t.Fatalf("the second entry must still be cached: %q %v", source, err)
	}
	if _, source, err := classifier.Verdict(ctx, models, cfg, "Request number ", true); err != nil || source != SourceClassifier {
		t.Fatalf("the first entry must have been evicted: %q %v", source, err)
	}
}
