package router

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
)

const clefFlash = "cloudflare-workers-ai/@cf/cloudflare/clef-flash"

type decisioner struct {
	*portstest.Fake
	calls []ports.ClassifyRequest
	reply func(index int, req ports.ClassifyRequest) (ports.ClassifyResult, error)
}

type chatOnly struct {
	ports.Models
}

func newDecisioner(res ports.ClassifyResult) *decisioner {
	d := &decisioner{Fake: portstest.New("", "")}
	d.reply = func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) { return res, nil }
	d.ClassifyFn = func(_ context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		d.calls = append(d.calls, req)
		return d.reply(len(d.calls)-1, req)
	}
	d.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
		return ports.CompleteResponse{}, errors.New("classify mode must not chat")
	}
	return d
}

func classifyRouter() modelconfig.Router {
	cfg := testRouter()
	cfg.Decider = clefFlash
	cfg.DeciderMode = modelconfig.DeciderModeClassify
	return cfg
}

func choice(choice string, probabilities map[string]float64, confidence float64) ports.ClassifierAnswer {
	return ports.ClassifierAnswer{Type: "choice", Choice: choice, Probabilities: probabilities, Confidence: confidence}
}

func TestClassifierDistributionInClassifyMode(t *testing.T) {
	cfg := classifyRouter()
	models := newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
		"category": choice("coding", map[string]float64{"coding": 0.6, "reasoning": 0.2, "bogus": 0.2, "language": 0}, 0.6),
	}})
	classifier := NewClassifier()
	prompt := "Explain the parser and then refactor it across three packages"

	dist, source := classifier.Distribution(context.Background(), models, cfg, "plan", prompt, true)
	if source != SourceClassifier || len(models.calls) != 1 {
		t.Fatalf("first = %q after %d calls", source, len(models.calls))
	}
	assertDist(t, dist, map[string]float64{"coding": 0.525, "reasoning": 0.355, "language": 0.12})
	req := models.calls[0]
	if req.Model != (ports.ModelRef{Provider: "cloudflare-workers-ai", ID: "@cf/cloudflare/clef-flash"}) {
		t.Fatalf("model = %+v, want the configured decider", req.Model)
	}
	if !reflect.DeepEqual(req.State, map[string]any{"stage": "plan", "prompt": prompt}) {
		t.Fatalf("state = %+v", req.State)
	}
	question := req.Questions["category"]
	if len(req.Questions) != 1 || question.Type != "choice" || question.Instructions != categoryInstructions {
		t.Fatalf("question = %+v", req.Questions)
	}
	criteria, ok := question.Criteria.(map[string]string)
	if !ok || !reflect.DeepEqual(criteria, map[string]string{
		"agentic": "multi-step tool use and repo edits", "coding": "write or explain code in one shot", "reasoning": "design, research synthesis, math, logic",
		"data": "tables, CSV/JSON, quantitative analysis", "language": "summaries, prose, instruction following, handoffs",
	}) {
		t.Fatalf("criteria = %#v", question.Criteria)
	}
	if _, source := classifier.Distribution(context.Background(), models, cfg, "plan", prompt, true); source != SourceCache || len(models.calls) != 1 {
		t.Fatalf("second = %q after %d calls, want a cache hit", source, len(models.calls))
	}
	if _, source := classifier.Distribution(context.Background(), models, cfg, "plan", "Another task entirely", true); source != SourceClassifier || len(models.calls) != 2 {
		t.Fatalf("a new prompt must be classified: %q", source)
	}

	long := strings.Repeat("Detail ", 600)
	classifier = NewClassifier()
	if _, source := classifier.Distribution(context.Background(), models, cfg, "review", long, true); source != SourceClassifier {
		t.Fatalf("long prompt = %q", source)
	}
	if state := models.calls[2].State; !reflect.DeepEqual(state, map[string]any{"stage": "review", "prompt": TruncatePrompt(long, cfg.MaxClassifyChars)}) {
		t.Fatalf("long prompts must be truncated like the complete path: %+v", state)
	}
	if _, source := classifier.Distribution(context.Background(), models, cfg, "execute", "Refactor the scheduler", true); source != SourcePrior || len(models.calls) != 3 {
		t.Fatalf("a decisive stage prior must still skip the decider: %q", source)
	}

	custom := classifyRouter()
	custom.Categories["ops"] = map[string]float64{"reasoning": 1}
	models = newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("ops", map[string]float64{"ops": 1}, 1)}})
	dist, source = NewClassifier().Distribution(context.Background(), models, custom, "plan", "Run the deploy", true)
	if source != SourceClassifier {
		t.Fatalf("custom label = %q", source)
	}
	assertDist(t, dist, map[string]float64{"ops": 0.7, "reasoning": 0.18, "language": 0.12})
	if criteria := models.calls[0].Questions["category"].Criteria.(map[string]string); criteria["ops"] != "ops" || len(criteria) != 6 {
		t.Fatalf("a label without a definition must describe itself: %v", criteria)
	}

	heavy := classifyRouter()
	*heavy.ClassifierWeight = 1
	dist, _ = NewClassifier().Distribution(context.Background(), newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("coding", map[string]float64{"coding": 0.5, "data": 0.5}, 0)}}), heavy, "plan", "Explain", true)
	assertDist(t, dist, map[string]float64{"coding": 0.5, "data": 0.5})

	clamped := classifyRouter()
	clamped.MaxClassifyChars = 50
	models = newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("coding", map[string]float64{"coding": 1.7, "reasoning": 0.3}, 0)}})
	NewClassifier().Distribution(context.Background(), models, clamped, "plan", strings.Repeat("x", 80), true)
	if got := models.calls[0].State["prompt"].(string); len([]rune(got)) != 50 {
		t.Fatalf("state prompt = %d runes, want maxClassifyChars", len([]rune(got)))
	}
}

func TestClassifierDistributionClassifyFallsBack(t *testing.T) {
	cfg := classifyRouter()
	ctx := context.Background()
	prior := Prior(cfg, "plan")
	cases := map[string]func(int, ports.ClassifyRequest) (ports.ClassifyResult, error){
		"stop reason error": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "error", ErrorMessage: "429", Answers: map[string]ports.ClassifierAnswer{"category": choice("coding", map[string]float64{"coding": 1}, 1)}}, nil
		},
		"stop reason aborted": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "aborted"}, nil
		},
		"transport error": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{}, errors.New("adapter is gone")
		},
		"missing answer": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop"}, nil
		},
		"wrong answer type": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": {Type: "bool", Probability: 1}}}, nil
		},
		"unknown labels only": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("zzz", map[string]float64{"zzz": 1}, 1)}}, nil
		},
		"empty probabilities": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("coding", nil, 1)}}, nil
		},
		"non-finite probabilities": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"category": choice("coding", map[string]float64{"coding": math.NaN(), "reasoning": math.Inf(-1)}, 1)}}, nil
		},
	}
	for name, reply := range cases {
		models := newDecisioner(ports.ClassifyResult{})
		models.reply = reply
		dist, source := NewClassifier().Distribution(ctx, models, cfg, "plan", "Explain the parser", true)
		if source != SourceFallback {
			t.Errorf("%s: source = %q, want fallback", name, source)
		}
		assertDist(t, dist, prior)
		if len(models.calls) != 1 {
			t.Errorf("%s: calls = %d, want 1", name, len(models.calls))
		}
		if _, source := NewClassifier().Distribution(ctx, models, cfg, "plan", "Explain the parser", true); source != SourceFallback || len(models.calls) != 2 {
			t.Errorf("%s: failures must not be cached: %q after %d calls", name, source, len(models.calls))
		}
	}

	chat := &decisioner{Fake: portstest.New("", "")}
	chat.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
		return textReply(`{"c":"coding","p":1}`), nil
	}
	dist, source := NewClassifier().Distribution(ctx, chatOnly{chat.Fake}, cfg, "plan", "Explain the parser", true)
	if source != SourceFallback {
		t.Fatalf("models without a classifier = %q, want fallback", source)
	}
	assertDist(t, dist, prior)
	if _, source := NewClassifier().Distribution(ctx, newDecisioner(ports.ClassifyResult{StopReason: "stop"}), cfg, "plan", "Explain the parser", false); source != SourceFallback {
		t.Fatalf("a decider that is not ready must fall back without a call: %q", source)
	}
	if len(chat.calls) != 0 {
		t.Fatalf("a models without a classifier must not be asked: %+v", chat.calls)
	}
	if _, source := NewClassifier().Distribution(ctx, nil, cfg, "plan", "Explain the parser", true); source != SourceFallback {
		t.Fatalf("nil models = %q", source)
	}
}

func TestVerdictInClassifyMode(t *testing.T) {
	cfg := classifyRouter()
	models := newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
		"followup": {Type: "bool", Probability: 0.1},
		"stage":    choice("execute", map[string]float64{"execute": 0.9, "plan": 0.1}, 0.7),
	}})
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
	if req.Model != (ports.ModelRef{Provider: "cloudflare-workers-ai", ID: "@cf/cloudflare/clef-flash"}) || !reflect.DeepEqual(req.State, map[string]any{"prompt": prompt}) {
		t.Fatalf("request = %+v", req)
	}
	followup := req.Questions["followup"]
	stage := req.Questions["stage"]
	if len(req.Questions) != 2 || followup.Type != "bool" || !strings.Contains(followup.Instructions, verdictFollowupDefinition) || !strings.Contains(followup.Instructions, "without history") {
		t.Fatalf("followup question = %+v", followup)
	}
	if !reflect.DeepEqual(followup.Criteria, map[string]string{"true": verdictFollowupTrue, "false": verdictFollowupFalse}) {
		t.Fatalf("followup criteria = %#v", followup.Criteria)
	}
	if stage.Type != "choice" || !strings.Contains(stage.Instructions, "without history") || !reflect.DeepEqual(stage.Criteria, verdictCriteria) || len(verdictCriteria) != 5 {
		t.Fatalf("stage question = %+v", stage)
	}
	if _, source, err := classifier.Verdict(context.Background(), models, cfg, "  Change\tthe\n\nretry delay to 45 seconds and update the scheduler tests.  ", true); err != nil || source != SourceCache || len(models.calls) != 1 {
		t.Fatalf("second = %q %v after %d calls, want a cache hit", source, err, len(models.calls))
	}

	cases := map[string]struct {
		answer ports.ClassifierAnswer
		want   Verdict
	}{
		"confidence without probabilities":      {choice("research", nil, 0.75), Verdict{S: "r", SP: 0.75, Work: 0.75}},
		"probabilities win over confidence":     {choice("design", map[string]float64{"design": 0.5}, 0.99), Verdict{S: "d", SP: 0.5, Work: 0.5}},
		"work subtracts none":                   {choice("execute", map[string]float64{"execute": 0.4, "none": 0.25}, 0.4), Verdict{S: "e", SP: 0.4, Work: 0.75}},
		"none":                                  {choice("none", map[string]float64{"none": 0.75}, 0.9), Verdict{S: "n", SP: 0.75, Work: 0.25}},
		"uppercase label":                       {choice("Execute", map[string]float64{"execute": 0.9}, 0.9), Verdict{S: "e", SP: 0.9, Work: 0.9}},
		"padded label":                          {choice(" plan ", map[string]float64{"plan": 0.9}, 0.9), Verdict{S: "p", SP: 0.9, Work: 0.9}},
		"unknown label is kept":                 {choice("x", map[string]float64{"x": 0.9}, 0.9), Verdict{S: "x", SP: 0.9, Work: 0.9}},
		"choice missing from the probabilities": {choice("plan", map[string]float64{"execute": 0.9}, 0.6), Verdict{S: "p", SP: 0.6, Work: 0.6}},
		"clamped":                               {choice("plan", map[string]float64{"plan": 1.7}, -1), Verdict{S: "p", SP: 1, Work: 1}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			models := newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"followup": {Type: "bool", Probability: 1.2}, "stage": tc.answer}})
			v, source, err := NewClassifier().Verdict(context.Background(), models, cfg, "Request "+name, true)
			if err != nil || source != SourceClassifier {
				t.Fatalf("verdict = %+v %q %v", v, source, err)
			}
			want := tc.want
			want.F = 1
			if v != want {
				t.Fatalf("verdict = %+v, want %+v", v, want)
			}
		})
	}

	if !strings.Contains(VerdictSystemPrompt, verdictFollowupDefinition) {
		t.Fatal("the classify-mode follow-up definition must match the complete-mode prompt")
	}
	for label, criterion := range verdictCriteria {
		if !strings.Contains(VerdictSystemPrompt, label+" ("+criterion+")") {
			t.Errorf("stage criterion %q must match the complete-mode prompt: %q", label, criterion)
		}
	}
}

func TestVerdictClassifyErrorsNeverCache(t *testing.T) {
	cfg := classifyRouter()
	ctx := context.Background()
	cases := map[string]func(int, ports.ClassifyRequest) (ports.ClassifyResult, error){
		"stop reason error": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "error", ErrorMessage: "429", Answers: map[string]ports.ClassifierAnswer{"followup": {Type: "bool"}, "stage": choice("execute", map[string]float64{"execute": 1}, 1)}}, nil
		},
		"transport error": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{}, errors.New("adapter is gone")
		},
		"missing followup": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"stage": choice("execute", map[string]float64{"execute": 1}, 1)}}, nil
		},
		"missing stage": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"followup": {Type: "bool", Probability: 0.1}}}, nil
		},
		"followup is a choice": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"followup": choice("true", map[string]float64{"true": 1}, 1), "stage": choice("execute", map[string]float64{"execute": 1}, 1)}}, nil
		},
		"stage is a bool": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"followup": {Type: "bool", Probability: 0.1}, "stage": {Type: "bool", Probability: 1}}}, nil
		},
		"nan probability": func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
			return ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{"followup": {Type: "bool", Probability: math.NaN()}, "stage": choice("execute", map[string]float64{"execute": 1}, 1)}}, nil
		},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			models := newDecisioner(ports.ClassifyResult{})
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
	models := newDecisioner(ports.ClassifyResult{})
	models.reply = func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
		return ports.ClassifyResult{StopReason: "error", ErrorMessage: "429"}, nil
	}
	if _, _, err := NewClassifier().Verdict(ctx, models, cfg, "Change the retry delay", true); !errors.Is(err, ErrBadVerdict) || !strings.Contains(err.Error(), "429") {
		t.Fatalf("a provider error must be a bad verdict carrying the message: %v", err)
	}
	models.reply = func(int, ports.ClassifyRequest) (ports.ClassifyResult, error) {
		return ports.ClassifyResult{}, errors.New("adapter is gone")
	}
	if _, _, err := NewClassifier().Verdict(ctx, models, cfg, "Change the retry delay", true); err == nil || !strings.Contains(err.Error(), "decider verdict failed: adapter is gone") {
		t.Fatalf("a transport error must be wrapped: %v", err)
	}

	chat := &decisioner{Fake: portstest.New("", "")}
	chat.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
		return textReply(`{"f":0.1,"s":"e","sp":0.9}`), nil
	}
	for name, models := range map[string]ports.Models{"chat only": chatOnly{chat.Fake}, "not ready": newDecisioner(ports.ClassifyResult{StopReason: "stop"}), "nil": nil} {
		if _, source, err := NewClassifier().Verdict(ctx, models, cfg, "Change the retry delay", name == "chat only"); !errors.Is(err, ErrDeciderUnavailable) || source != SourceFallback {
			t.Fatalf("%s: %q %v, want the decider to be unavailable", name, source, err)
		}
	}
	keyless := classifyRouter()
	keyless.Decider = "clef-flash"
	if _, _, err := NewClassifier().Verdict(ctx, newDecisioner(ports.ClassifyResult{}), keyless, "Change the retry delay", true); !errors.Is(err, ErrDeciderUnavailable) {
		t.Fatalf("a decider without a provider must fail: %v", err)
	}
}

func TestVerdictClassifyHonoursTheTimeout(t *testing.T) {
	cfg := classifyRouter()
	cfg.Primary = &modelconfig.PrimaryRouter{Enabled: true, TimeoutMs: 200}
	slow := newDecisioner(ports.ClassifyResult{})
	slow.ClassifyFn = func(ctx context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
		slow.calls = append(slow.calls, req)
		<-ctx.Done()
		return ports.ClassifyResult{}, ctx.Err()
	}
	started := time.Now()
	if _, source, err := NewClassifier().Verdict(context.Background(), slow, cfg, "Change the retry delay", true); err == nil || source != SourceFallback || time.Since(started) < 200*time.Millisecond {
		t.Fatalf("a stuck decider must fail after the timeout: %q %v after %v", source, err, time.Since(started))
	}
	if len(slow.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(slow.calls))
	}
}

func TestDeciderReadyFollowsTheDeciderMode(t *testing.T) {
	chat := &decisioner{Fake: portstest.New("", "")}
	chat.FindFn = func(_, _ string) (ports.ModelRef, bool) { return ports.ModelRef{}, false }
	classify := classifyRouter()
	complete := testRouter()
	complete.Decider = clefFlash
	if !DeciderReady(chat, classify) {
		t.Fatal("classify mode must accept any models that implement ModelClassifier, even when Find does not list the decider")
	}
	if DeciderReady(chatOnly{chat.Fake}, classify) || DeciderReady(nil, classify) {
		t.Fatal("classify mode must fall back without a classifier or models")
	}
	if DeciderReady(chat, complete) {
		t.Fatal("complete mode must still consult Find")
	}
	chat.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	if !DeciderReady(chat, complete) {
		t.Fatal("complete mode must accept a found chat model")
	}
	bare := testRouter()
	bare.Decider = "glm-5.3-flash"
	if DeciderReady(chat, bare) {
		t.Fatal("a decider without a provider is never ready")
	}
}
