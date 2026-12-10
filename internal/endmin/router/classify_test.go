package router

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
)

type scripted struct {
	*portstest.Fake
	calls  []ports.CompleteRequest
	reply  func(index int, req ports.CompleteRequest) (ports.CompleteResponse, error)
	findOK bool
}

func newScripted(text string) *scripted {
	s := &scripted{Fake: portstest.New("", ""), findOK: true}
	s.reply = func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
		return textReply(text), nil
	}
	s.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		s.calls = append(s.calls, req)
		return s.reply(len(s.calls)-1, req)
	}
	s.FindFn = func(_, _ string) (ports.ModelRef, bool) {
		return ports.ModelRef{}, s.findOK
	}
	return s
}

func textReply(text string) ports.CompleteResponse {
	return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: text}}}
}

func assertDist(t *testing.T, got map[string]float64, want map[string]float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("dist = %v, want %v", got, want)
	}
	for label, weight := range want {
		if !near(got[label], weight) {
			t.Fatalf("dist = %v, want %v", got, want)
		}
	}
}

func freshDefaultClassifier(t *testing.T) {
	t.Helper()
	previous := defaultClassifier
	defaultClassifier = NewClassifier()
	t.Cleanup(func() { defaultClassifier = previous })
}

func TestClassifierSkipsDecisiveStages(t *testing.T) {
	freshDefaultClassifier(t)
	cfg := testRouter()
	models := newScripted(`{"c":"coding","p":1}`)
	ctx := context.Background()

	for _, stage := range []string{"execute", "design"} {
		dist, source := defaultClassifier.Distribution(ctx, models, cfg, stage, "Refactor the scheduler and add tests", true)
		if source != SourcePrior {
			t.Fatalf("%s: source = %q, want prior", stage, source)
		}
		assertDist(t, dist, Prior(cfg, stage))
	}
	if len(models.calls) != 0 {
		t.Fatalf("a decisive stage prior must skip the classifier: %d calls", len(models.calls))
	}
	if !near(Prior(cfg, "execute")["agentic"], 0.8) || !near(Prior(cfg, "design")["reasoning"], 0.8) {
		t.Fatalf("execute and design must be decisive by default: %v %v", Prior(cfg, "execute"), Prior(cfg, "design"))
	}

	strict := testRouter()
	*strict.SkipThreshold = 0.9
	if _, source := defaultClassifier.Distribution(ctx, models, strict, "execute", "Refactor the scheduler and add tests", true); source != SourceClassifier {
		t.Fatalf("with skipThreshold 0.9 execute must be classified, source = %q", source)
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(models.calls))
	}
}

func TestClassifierCachesByStageAndNormalizedPrompt(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"c":"coding","p":1}`)
	ctx := context.Background()
	classifier := NewClassifier()

	dist, source := classifier.Distribution(ctx, models, cfg, "plan", "Summarize the API", true)
	if source != SourceClassifier || len(models.calls) != 1 {
		t.Fatalf("first = %q after %d calls, want classifier after 1", source, len(models.calls))
	}
	cached, source := classifier.Distribution(ctx, models, cfg, "plan", "Summarize the API", true)
	if source != SourceCache || len(models.calls) != 1 {
		t.Fatalf("second = %q after %d calls, want cache after 1", source, len(models.calls))
	}
	assertDist(t, cached, dist)

	if _, source = classifier.Distribution(ctx, models, cfg, "plan", "  Summarize\t the\n\nAPI  ", true); source != SourceCache || len(models.calls) != 1 {
		t.Fatalf("whitespace must not change the cache key: %q after %d calls", source, len(models.calls))
	}
	long := strings.Repeat("x", 2100)
	if _, source = classifier.Distribution(ctx, models, cfg, "plan", long, true); source != SourceClassifier {
		t.Fatalf("a new long prompt must be classified: %q", source)
	}
	if _, source = classifier.Distribution(ctx, models, cfg, "plan", long[:2099]+"y", true); source != SourceCache {
		t.Fatalf("prompts equal in the first 2 KiB must share a cache entry: %q", source)
	}
	if _, source = classifier.Distribution(ctx, models, cfg, "review", long, true); source != SourceClassifier {
		t.Fatalf("the stage is part of the cache key: %q", source)
	}
	if _, source = classifier.Distribution(ctx, models, cfg, "plan", "Summarize the CLI", true); source != SourceClassifier {
		t.Fatalf("a different prompt must be classified: %q", source)
	}
	if len(models.calls) != 4 {
		t.Fatalf("calls = %d, want 4", len(models.calls))
	}
	cached["coding"] = 0
	if again, _ := classifier.Distribution(ctx, models, cfg, "plan", "Summarize the API", true); !near(again["coding"], 0.7) {
		t.Fatalf("cache hits must return copies: %v", again)
	}
}

func TestClassifierCacheIsNamespacedByDeciderAndMode(t *testing.T) {
	ctx := context.Background()
	classifier := NewClassifier()
	prompt := "Map the architecture of the loader"
	chat := newScripted(`{"c":"coding","p":1}`)
	decisioner := newDecisioner(ports.ClassifyResult{StopReason: "stop", Answers: map[string]ports.ClassifierAnswer{
		"category": choice("reasoning", map[string]float64{"reasoning": 0.9, "language": 0.1}, 0.9),
	}})
	cfg := classifyRouter()
	if _, source := classifier.Distribution(ctx, decisioner, cfg, "research", prompt, true); source != SourceClassifier || len(decisioner.calls) != 1 {
		t.Fatalf("classify first = %q after %d calls", source, len(decisioner.calls))
	}
	if _, source := classifier.Distribution(ctx, decisioner, cfg, "research", prompt, true); source != SourceCache || len(decisioner.calls) != 1 {
		t.Fatalf("classify second = %q after %d calls, want cache", source, len(decisioner.calls))
	}
	other := cfg
	other.Decider = "cloudflare-workers-ai/@cf/other-decider"
	if _, source := classifier.Distribution(ctx, decisioner, other, "research", prompt, true); source != SourceClassifier || len(decisioner.calls) != 2 {
		t.Fatalf("another decider must be asked again: %q after %d calls", source, len(decisioner.calls))
	}
	complete := testRouter()
	complete.Decider = cfg.Decider
	if _, source := classifier.Distribution(ctx, chat, complete, "research", prompt, true); source != SourceClassifier || len(chat.calls) != 1 {
		t.Fatalf("complete mode must not reuse a classify distribution: %q after %d calls", source, len(chat.calls))
	}
	spelled := complete
	spelled.DeciderMode = modelconfig.DeciderModeComplete
	if _, source := classifier.Distribution(ctx, chat, spelled, "research", prompt, true); source != SourceCache || len(chat.calls) != 1 {
		t.Fatalf("the default mode is complete, so it must hit the cache: %q after %d calls", source, len(chat.calls))
	}
	if len(classifier.cache) != 3 {
		t.Fatalf("cache = %d entries, want 3 (classify, other decider, complete)", len(classifier.cache))
	}
}

func TestClassifierFallsBackToThePrior(t *testing.T) {
	cfg := testRouter()
	ctx := context.Background()
	prior := Prior(cfg, "plan")

	cases := map[string]func(index int, req ports.CompleteRequest) (ports.CompleteResponse, error){
		"not json": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) { return textReply("coding"), nil },
		"truncated json": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"c":"coding","p":0.9`), nil
		},
		"unknown label": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"c":"bogus","p":0.9}`), nil
		},
		"missing label": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) { return textReply(`{"p":0.9}`), nil },
		"wrong types": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return textReply(`{"c":"coding","p":"high"}`), nil
		},
		"array": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) { return textReply(`["coding"]`), nil },
		"empty content": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "stop"}, nil
		},
		"stop reason error": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{StopReason: "error", ErrorMessage: "429", Content: []ports.ContentBlock{{Type: "text", Text: `{"c":"coding","p":0.9}`}}}, nil
		},
		"transport error": func(int, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{}, errors.New("adapter is gone")
		},
	}
	for name, reply := range cases {
		models := newScripted("")
		models.reply = reply
		dist, source := NewClassifier().Distribution(ctx, models, cfg, "plan", "Explain the parser", true)
		if source != SourceFallback {
			t.Errorf("%s: source = %q, want fallback", name, source)
		}
		assertDist(t, dist, prior)
		if len(models.calls) != 1 {
			t.Errorf("%s: calls = %d, want 1", name, len(models.calls))
		}
	}

	models := newScripted(`{"c":"coding","p":1}`)
	if _, source := NewClassifier().Distribution(ctx, models, cfg, "plan", "Explain the parser", false); source != SourceFallback || len(models.calls) != 0 {
		t.Fatalf("a decider that is not ready must fall back without a call: %q after %d calls", source, len(models.calls))
	}
	if _, source := NewClassifier().Distribution(ctx, nil, cfg, "plan", "Explain the parser", true); source != SourceFallback {
		t.Fatalf("nil models must fall back: %q", source)
	}
}

func TestClassifierRequestLimits(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"c":"coding","p":1}`)
	prompt := strings.Repeat("Fix the parser. ", 800)
	if _, source := NewClassifier().Distribution(context.Background(), models, cfg, "plan", prompt, true); source != SourceClassifier {
		t.Fatalf("source = %q", source)
	}
	if len(models.calls) != 1 {
		t.Fatalf("calls = %d", len(models.calls))
	}
	req := models.calls[0]
	if req.MaxTokens != 40 || req.MaxTokens > 40 {
		t.Fatalf("maxTokens = %d, want at most 40", req.MaxTokens)
	}
	if req.Reasoning != "" {
		t.Fatalf("reasoning = %q, want off", req.Reasoning)
	}
	if req.CacheRetention != "short" {
		t.Fatalf("cacheRetention = %q, want short", req.CacheRetention)
	}
	if req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
		t.Fatalf("model = %+v, want the configured decider", req.Model)
	}
	if req.SystemPrompt != SystemPrompt(cfg) || len(req.SystemPrompt) > 600 {
		t.Fatalf("system prompt = %q (%d chars), want the %d-char prompt within 600", req.SystemPrompt, len(req.SystemPrompt), len(SystemPrompt(cfg)))
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Timestamp == 0 {
		t.Fatalf("messages = %+v", req.Messages)
	}
	header := "stage: plan\n\n"
	content := req.Messages[0].Content
	if !strings.HasPrefix(content, header) {
		t.Fatalf("user content must start with %q: %q", header, content)
	}
	body := strings.TrimPrefix(content, header)
	if got := len([]rune(body)); got > cfg.MaxClassifyChars {
		t.Fatalf("user body = %d chars, want at most %d", got, cfg.MaxClassifyChars)
	}
	if body != TruncatePrompt(prompt, cfg.MaxClassifyChars) || !strings.HasSuffix(body, prompt[len(prompt)-300:]) || !strings.HasPrefix(body, prompt[:1000]) {
		t.Fatalf("user body must keep the head and the last 300 chars")
	}

	short := newScripted(`{"c":"coding","p":1}`)
	if _, source := NewClassifier().Distribution(context.Background(), short, cfg, "plan", "Short task", true); source != SourceClassifier || short.calls[0].Messages[0].Content != header+"Short task" {
		t.Fatalf("short prompts must pass through whole: %+v", short.calls)
	}

	tight := testRouter()
	tight.MaxClassifyChars = 500
	small := newScripted(`{"c":"coding","p":1}`)
	NewClassifier().Distribution(context.Background(), small, tight, "plan", prompt, true)
	if got := len([]rune(small.calls[0].Messages[0].Content)); got > 500+len(header) {
		t.Fatalf("user content = %d chars, want at most maxClassifyChars plus the header", got)
	}
}

func TestClassifierClampsMaxTokensToTheDeciderLimit(t *testing.T) {
	cfg := testRouter()
	for _, tc := range []struct {
		name string
		info func(provider, id string) (ports.ModelInfo, bool)
		want int
	}{
		{"no info", nil, 40},
		{"smaller limit", func(string, string) (ports.ModelInfo, bool) { return ports.ModelInfo{MaxTokens: 8}, true }, 8},
		{"larger limit", func(string, string) (ports.ModelInfo, bool) { return ports.ModelInfo{MaxTokens: 100000}, true }, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := newScripted(`{"c":"coding","p":1}`)
			models.InfoFn = tc.info
			if _, source := NewClassifier().Distribution(context.Background(), models, cfg, "plan", "Explain the parser", true); source != SourceClassifier {
				t.Fatalf("source = %q", source)
			}
			if got := models.calls[0].MaxTokens; got != tc.want {
				t.Fatalf("maxTokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestClassifierBlendsWithTheStagePrior(t *testing.T) {
	cfg := testRouter()
	ctx := context.Background()
	prior := map[string]float64{"reasoning": 0.6, "language": 0.4}

	cases := []struct {
		name  string
		reply string
		want  map[string]float64
	}{
		{"label with alternative", `{"c":"coding","p":0.9,"alt":"reasoning"}`, map[string]float64{"coding": 0.63, "reasoning": 0.25, "language": 0.12}},
		{"label only", `{"c":"coding","p":0.9}`, map[string]float64{"coding": 0.63, "reasoning": 0.222, "language": 0.148}},
		{"unknown alternative", `{"c":"coding","p":0.8,"alt":"zzz"}`, map[string]float64{"coding": 0.56, "reasoning": 0.264, "language": 0.176}},
		{"alternative equals the label", `{"c":"coding","p":0.8,"alt":"coding"}`, map[string]float64{"coding": 0.56, "reasoning": 0.264, "language": 0.176}},
		{"confidence above one", `{"c":"coding","p":1.7,"alt":"reasoning"}`, map[string]float64{"coding": 0.7, "reasoning": 0.18, "language": 0.12}},
		{"confidence below zero", `{"c":"coding","p":-0.5,"alt":"reasoning"}`, map[string]float64{"reasoning": 0.88, "language": 0.12}},
		{"confidence missing", `{"c":"data"}`, map[string]float64{"data": 0.7, "reasoning": 0.18, "language": 0.12}},
		{"prose around json", `Sure! {"c":"data","p":0.7,"alt":"language"} done`, map[string]float64{"data": 0.49, "language": 0.33, "reasoning": 0.18}},
		{"text blocks joined", `{"c":"language","p":0.5,"alt":"data"}`, map[string]float64{"language": 0.47, "data": 0.35, "reasoning": 0.18}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			models := newScripted(tc.reply)
			dist, source := NewClassifier().Distribution(ctx, models, cfg, "plan", "Explain the parser", true)
			if source != SourceClassifier {
				t.Fatalf("source = %q", source)
			}
			assertDist(t, dist, tc.want)
			total := 0.0
			for _, weight := range dist {
				total += weight
			}
			if !near(total, 1) {
				t.Fatalf("dist %v sums to %v, want 1", dist, total)
			}
		})
	}

	heavy := testRouter()
	*heavy.ClassifierWeight = 1
	dist, _ := NewClassifier().Distribution(ctx, newScripted(`{"c":"coding","p":0.9,"alt":"reasoning"}`), heavy, "plan", "Explain", true)
	assertDist(t, dist, map[string]float64{"coding": 0.9, "reasoning": 0.1})

	light := testRouter()
	*light.ClassifierWeight = 0
	dist, source := NewClassifier().Distribution(ctx, newScripted(`{"c":"coding","p":0.9}`), light, "plan", "Explain", true)
	assertDist(t, dist, prior)
	if source != SourceClassifier {
		t.Fatalf("source = %q", source)
	}

	custom := testRouter()
	custom.Categories["ops"] = map[string]float64{"reasoning": 1}
	dist, _ = NewClassifier().Distribution(ctx, newScripted(`{"c":"ops","p":1}`), custom, "plan", "Explain", true)
	assertDist(t, dist, map[string]float64{"ops": 0.7, "reasoning": 0.18, "language": 0.12})
}

func TestPriorIsNormalizedPerStage(t *testing.T) {
	cfg := testRouter()
	prior := Prior(cfg, "review")
	assertDist(t, prior, map[string]float64{"coding": 0.6, "reasoning": 0.4})
	prior["coding"] = 0
	if cfg.StagePriors["review"]["coding"] != 0.6 {
		t.Fatal("Prior must return a copy")
	}
	assertDist(t, Prior(cfg, "compaction"), map[string]float64{"agentic": 0.2, "coding": 0.2, "data": 0.2, "language": 0.2, "reasoning": 0.2})
	assertDist(t, Prior(cfg, ""), map[string]float64{"agentic": 0.2, "coding": 0.2, "data": 0.2, "language": 0.2, "reasoning": 0.2})

	rough := testRouter()
	rough.StagePriors["review"] = map[string]float64{"coding": 3, "reasoning": 1, "data": 0}
	assertDist(t, Prior(rough, "review"), map[string]float64{"coding": 0.75, "reasoning": 0.25})
	rough.StagePriors["review"] = map[string]float64{"coding": -1}
	assertDist(t, Prior(rough, "review"), map[string]float64{"agentic": 0.2, "coding": 0.2, "data": 0.2, "language": 0.2, "reasoning": 0.2})
	if got := Prior(modelconfig.Router{}, "plan"); len(got) != 0 {
		t.Fatalf("a router without labels has an empty prior: %v", got)
	}
}

func TestSystemPromptListsLabels(t *testing.T) {
	cfg := testRouter()
	prompt := SystemPrompt(cfg)
	for _, want := range []string{"agentic: multi-step tool use and repo edits\n", "coding: write or explain code in one shot\n", "reasoning: design, research synthesis, math, logic\n", "data: tables, CSV/JSON, quantitative analysis\n", "language: summaries, prose, instruction following, handoffs\n", `Reply JSON only: {"c":"<label>","p":<0.0-1.0>,"alt":"<label>"}`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q: %q", want, prompt)
		}
	}
	if len(prompt) > 600 {
		t.Fatalf("system prompt = %d chars, want at most 600", len(prompt))
	}
	if strings.Index(prompt, "agentic:") > strings.Index(prompt, "coding:") || strings.Index(prompt, "coding:") > strings.Index(prompt, "reasoning:") {
		t.Fatalf("labels must be listed in sorted order: %q", prompt)
	}
	custom := testRouter()
	custom.Categories["ops"] = map[string]float64{"reasoning": 1}
	if got := SystemPrompt(custom); !strings.Contains(got, "\nops:\n") || len(got) > 600 {
		t.Fatalf("a label without a definition gets a bare line: %q", got)
	}
}

func TestTruncatePrompt(t *testing.T) {
	if got := TruncatePrompt("short", 2000); got != "short" {
		t.Fatalf("short prompt = %q", got)
	}
	exact := strings.Repeat("a", 2000)
	if got := TruncatePrompt(exact, 2000); got != exact {
		t.Fatal("a prompt at the limit must pass through")
	}
	if got := TruncatePrompt(strings.Repeat("a", 2001), 0); len(got) != 2001 {
		t.Fatal("maxChars 0 disables truncation")
	}
	long := strings.Repeat("h", 5000) + strings.Repeat("t", 300)
	got := TruncatePrompt(long, 2000)
	if got != long[:1695]+"\n...\n"+long[len(long)-300:] {
		t.Fatalf("truncated prompt = %q…", got[:20])
	}
	if n := len([]rune(got)); n != 2000 {
		t.Fatalf("truncated length = %d runes, want 2000", n)
	}
	tiny := TruncatePrompt(long, 305)
	if tiny != long[:305] {
		t.Fatalf("maxChars at or below tail+ellipsis cuts plainly: %q", tiny)
	}
	multibyte := strings.Repeat("é", 3000)
	got = TruncatePrompt(multibyte, 2000)
	if !utf8.ValidString(got) || !strings.Contains(got, "\n...\n") || len([]rune(got)) != 2000 || got[:100] != multibyte[:100] {
		t.Fatalf("truncation must respect rune boundaries: %q", got[:12])
	}
}

func TestClassifierCacheEvictsLeastRecentlyUsed(t *testing.T) {
	cfg := testRouter()
	models := newScripted(`{"c":"coding","p":1}`)
	classifier := NewClassifier()
	ctx := context.Background()
	for i := range cacheEntries {
		if _, source := classifier.Distribution(ctx, models, cfg, "plan", "task "+strings.Repeat("x", i), true); source != SourceClassifier {
			t.Fatalf("fill %d: source = %q", i, source)
		}
	}
	if len(models.calls) != cacheEntries || len(classifier.order) != cacheEntries {
		t.Fatalf("calls = %d, order = %d", len(models.calls), len(classifier.order))
	}
	if _, source := classifier.Distribution(ctx, models, cfg, "plan", "task ", true); source != SourceCache {
		t.Fatalf("the first entry must still be cached: %q", source)
	}
	if _, source := classifier.Distribution(ctx, models, cfg, "plan", "task "+strings.Repeat("x", cacheEntries), true); source != SourceClassifier {
		t.Fatalf("the 513th prompt must be classified: %q", source)
	}
	if len(classifier.order) != cacheEntries || classifier.order[0] != cacheKey(cfg, "plan", "task "+strings.Repeat("x", 2)) {
		t.Fatalf("order = %d entries starting at %q, want the second-filled entry at the front after evicting the least recently used one", len(classifier.order), classifier.order[0])
	}
	if _, source := classifier.Distribution(ctx, models, cfg, "plan", "task ", true); source != SourceCache {
		t.Fatalf("a touched entry must survive eviction: %q", source)
	}
	if _, source := classifier.Distribution(ctx, models, cfg, "plan", "task "+strings.Repeat("x", 1), true); source != SourceClassifier {
		t.Fatalf("the least recently used entry must be evicted: %q", source)
	}
	if len(models.calls) != cacheEntries+2 {
		t.Fatalf("calls = %d, want %d", len(models.calls), cacheEntries+2)
	}
	if DefaultClassifier() == NewClassifier() {
		t.Fatal("DefaultClassifier must return the shared instance")
	}
}

func TestClassifierKeyIgnoresTrailingDifferences(t *testing.T) {
	cfg := testRouter()
	if cacheKey(cfg, "plan", "a  b") != cacheKey(cfg, "plan", " a b ") || cacheKey(cfg, "plan", "a\nb") != cacheKey(cfg, "plan", "a\tb") {
		t.Fatal("whitespace must be normalized in the key")
	}
	if cacheKey(cfg, "plan", "a") == cacheKey(cfg, "review", "a") || cacheKey(cfg, "plan", "a") == cacheKey(cfg, "plan", "b") {
		t.Fatal("the stage and the prompt must separate keys")
	}
	base := strings.Repeat("m", cacheKeyBytes)
	if cacheKey(cfg, "plan", base) != cacheKey(cfg, "plan", base+"tail") {
		t.Fatal("only the first 2 KiB must matter")
	}
	wide := strings.Repeat("é", 1500)
	if cacheKey(cfg, "plan", wide) != cacheKey(cfg, "plan", wide+"z") {
		t.Fatal("cutting at 2 KiB must land on a rune boundary")
	}
	other := cfg
	other.Decider = "zai/glm-5.4"
	classify := cfg
	classify.DeciderMode = modelconfig.DeciderModeClassify
	complete := cfg
	complete.DeciderMode = modelconfig.DeciderModeComplete
	if cacheKey(cfg, "plan", "a") == cacheKey(other, "plan", "a") || cacheKey(cfg, "plan", "a") == cacheKey(classify, "plan", "a") {
		t.Fatal("the decider and its mode must separate keys")
	}
	if cacheKey(cfg, "plan", "a") != cacheKey(complete, "plan", "a") || cacheKey(cfg, "plan", "a") == verdictKey(cfg, "a") {
		t.Fatal("the default mode is complete, and verdicts and categories must not share keys")
	}
	if verdictKey(cfg, "a") == verdictKey(other, "a") || verdictKey(cfg, "a") == verdictKey(classify, "a") {
		t.Fatal("the verdict key must include the decider and its mode too")
	}
}
