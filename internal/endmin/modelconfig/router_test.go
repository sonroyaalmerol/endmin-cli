package modelconfig_test

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestDefaultRouterValues(t *testing.T) {
	router := modelconfig.DefaultRouter()
	if router.Enabled || router.Decider != "" || router.DataPath != "" {
		t.Fatalf("default header = %+v", router)
	}
	if *router.SkipThreshold != 0.75 || *router.ClassifierWeight != 0.7 || *router.QuotaShadowPrice != 0.02 || *router.UnknownPenalty != 0.05 {
		t.Fatalf("default scalars = %+v", router)
	}
	if router.MaxClassifyChars != 2000 || router.StaleDays != 45 {
		t.Fatalf("default ints = %+v", router)
	}
	if want := []string{"antigravity", "ollama-cloud", "opencode-go"}; !reflect.DeepEqual(router.QuotaProviders, want) {
		t.Fatalf("quotaProviders = %q, want %q", router.QuotaProviders, want)
	}
	wantCategories := map[string]map[string]float64{
		"agentic":   {"long_agentic": 0.6, "coding": 0.2, "browser": 0.2},
		"coding":    {"coding": 0.8, "long_agentic": 0.2},
		"reasoning": {"reasoning": 0.6, "design": 0.25, "data_analysis": 0.15},
		"data":      {"data_analysis": 0.8, "reasoning": 0.2},
		"language":  {"research": 0.6, "design": 0.4},
	}
	if !reflect.DeepEqual(router.Categories, wantCategories) {
		t.Fatalf("categories = %+v", router.Categories)
	}
	wantPriors := map[string]map[string]float64{
		"execute":  {"agentic": 0.8, "coding": 0.2},
		"plan":     {"reasoning": 0.6, "language": 0.4},
		"design":   {"reasoning": 0.8, "language": 0.2},
		"research": {"reasoning": 0.6, "language": 0.4},
		"discover": {"reasoning": 0.6, "language": 0.4},
		"review":   {"coding": 0.6, "reasoning": 0.4},
	}
	if !reflect.DeepEqual(router.StagePriors, wantPriors) {
		t.Fatalf("stagePriors = %+v", router.StagePriors)
	}
	wantLambda := map[string]float64{"default": 0.15, "execute": 0.10, "review": 0.10, "design": 0.12, "plan": 0.15, "research": 0.20, "discover": 0.20}
	if !reflect.DeepEqual(router.Lambda, wantLambda) {
		t.Fatalf("lambda = %+v", router.Lambda)
	}
	if want := map[string]float64{"default": 0.35, "execute": 0.5}; !reflect.DeepEqual(router.Floor, want) {
		t.Fatalf("floor = %+v", router.Floor)
	}
	if want := map[string]int{"default": 1500, "execute": 4000}; !reflect.DeepEqual(router.OutTokens, want) {
		t.Fatalf("outTokens = %+v", router.OutTokens)
	}
	if err := router.Validate(); err != nil {
		t.Fatalf("DefaultRouter().Validate() = %v", err)
	}
	for stage, want := range map[string]float64{"execute": 0.10, "review": 0.10, "design": 0.12, "plan": 0.15, "research": 0.20, "discover": 0.20, "compaction": 0.15, "": 0.15} {
		if got := router.LambdaFor(stage); got != want {
			t.Errorf("LambdaFor(%q) = %v, want %v", stage, got, want)
		}
	}
	for stage, want := range map[string]float64{"execute": 0.5, "plan": 0.35, "": 0.35} {
		if got := router.FloorFor(stage); got != want {
			t.Errorf("FloorFor(%q) = %v, want %v", stage, got, want)
		}
	}
	for stage, want := range map[string]int{"execute": 4000, "plan": 1500, "": 1500} {
		if got := router.OutTokensFor(stage); got != want {
			t.Errorf("OutTokensFor(%q) = %v, want %v", stage, got, want)
		}
	}

	cfg := modelconfig.Config{}
	if cfg.Router != nil {
		t.Fatalf("Config{}.Router = %+v, want nil so the router stays off", cfg.Router)
	}
	if got := cfg.RouterConfig(); !reflect.DeepEqual(got, modelconfig.DefaultRouter()) {
		t.Fatalf("RouterConfig without a block = %+v, want the defaults", got)
	}
}

func TestRouterPolicyDefaultsAndLayering(t *testing.T) {
	for _, cfg := range []modelconfig.Router{{}, modelconfig.DefaultRouter(), (modelconfig.Router{}).Layered()} {
		if !reflect.DeepEqual(cfg.OpenWeightOnly(), []string{"opencode-go", "ollama-cloud"}) || cfg.MaxTierFor("execute") != modelconfig.TierStandard || cfg.MaxTierFor("discover") != modelconfig.TierStandard || cfg.MaxTierFor("review") != modelconfig.TierFrontier {
			t.Fatalf("unexpected default policy: %+v", cfg)
		}
	}
	cfg := modelconfig.Router{OpenWeightProviders: []string{}, MaxTier: map[string]string{"execute": " Light "}}.Layered()
	if ok, _ := cfg.Eligible("opencode-go/grok-4.7"); !ok || cfg.OpenWeightProviders == nil || cfg.MaxTierFor("execute") != modelconfig.TierLight || cfg.MaxTierFor("discover") != modelconfig.TierStandard {
		t.Fatalf("unexpected layered policy: %+v", cfg)
	}
	cfg.MaxTier[modelconfig.DefaultStage] = "LIGHT"
	if got := cfg.MaxTierFor("review"); got.String() != "light" {
		t.Fatalf("default ceiling = %s", got)
	}
	cfg.MaxTier["review"] = "bad"
	if got := cfg.MaxTierFor("review"); got != modelconfig.TierFrontier {
		t.Fatalf("invalid ceiling = %s", got)
	}
}

func TestDefaultRouterJSONRoundTrip(t *testing.T) {
	raw, err := json.Marshal(modelconfig.DefaultRouter())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"enabled":false`, `"decider":""`, `"skipThreshold":0.75`, `"classifierWeight":0.7`, `"quotaShadowPrice":0.02`, `"unknownPenalty":0.05`, `"maxClassifyChars":2000`, `"staleDays":45`, `"dataPath":""`, `"quotaProviders":["antigravity","ollama-cloud","opencode-go"]`, `"scoreOverrides":null`, `"aliases":null`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("json lacks %s: %s", want, raw)
		}
	}
	dir := t.TempDir()
	want := modelconfig.DefaultRouter()
	writeFile(t, dir, `{"router":`+string(raw)+`}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load with the marshaled default router = %v", err)
	}
	if !reflect.DeepEqual(cfg.Router, &want) {
		t.Fatalf("router after round trip = %+v", cfg.Router)
	}
	if raw, err := json.Marshal(cfg); err != nil || !strings.Contains(string(raw), `"router":{"enabled":false,"decider":""`) || strings.Contains(string(raw), `"router":null`) {
		t.Fatalf("Config json = %s (%v), want the router block", raw, err)
	}
	without, err := json.Marshal(modelconfig.Config{})
	if err != nil || strings.Contains(string(without), "router") {
		t.Fatalf("Config json without a router must omit the key: %s (%v)", without, err)
	}
}

func TestLoadRouterBlock(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"router":{"enabled":true,"decider":"zai/glm-5.4","skipThreshold":0.9,"classifierWeight":0.5,"quotaShadowPrice":0.03,"unknownPenalty":0.1,"maxClassifyChars":1200,"staleDays":10,"dataPath":"/data/lb.json","quotaProviders":["antigravity"],"categories":{"coding":{"coding":1}},"stagePriors":{"plan":{"reasoning":1}},"scoreOverrides":{"zai/glm-5.4":{"coding":80}},"lambda":{"execute":0.05,"default":0.2},"floor":{"execute":0.6},"outTokens":{"execute":9000},"aliases":{"zai/glm-5.4":"glm-5.4"}}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	want := &modelconfig.Router{
		Enabled:          true,
		Decider:          "zai/glm-5.4",
		SkipThreshold:    new(0.9),
		ClassifierWeight: new(0.5),
		QuotaShadowPrice: new(0.03),
		UnknownPenalty:   new(0.1),
		MaxClassifyChars: 1200,
		StaleDays:        10,
		DataPath:         "/data/lb.json",
		QuotaProviders:   []string{"antigravity"},
		Categories:       map[string]map[string]float64{"coding": {"coding": 1}},
		StagePriors:      map[string]map[string]float64{"plan": {"reasoning": 1}},
		ScoreOverrides:   map[string]map[string]float64{"zai/glm-5.4": {"coding": 80}},
		Lambda:           map[string]float64{"execute": 0.05, "default": 0.2},
		Floor:            map[string]float64{"execute": 0.6},
		OutTokens:        map[string]int{"execute": 9000},
		Aliases:          map[string]string{"zai/glm-5.4": "glm-5.4"},
	}
	if !reflect.DeepEqual(cfg.Router, want) {
		t.Fatalf("Router = %+v\nwant %+v", cfg.Router, want)
	}

	layered := cfg.RouterConfig()
	if !layered.Enabled || layered.Decider != "zai/glm-5.4" || *layered.SkipThreshold != 0.9 || *layered.ClassifierWeight != 0.5 || *layered.QuotaShadowPrice != 0.03 || *layered.UnknownPenalty != 0.1 || layered.MaxClassifyChars != 1200 || layered.StaleDays != 10 || layered.DataPath != "/data/lb.json" {
		t.Fatalf("layered scalars = %+v", layered)
	}
	if !reflect.DeepEqual(layered.QuotaProviders, []string{"antigravity"}) {
		t.Fatalf("layered quotaProviders = %q", layered.QuotaProviders)
	}
	if !reflect.DeepEqual(layered.Categories["coding"], map[string]float64{"coding": 1}) || !reflect.DeepEqual(layered.Categories["reasoning"], modelconfig.DefaultRouter().Categories["reasoning"]) || len(layered.Categories) != 5 {
		t.Fatalf("layered categories = %+v, want coding replaced by key and the other labels kept", layered.Categories)
	}
	if !reflect.DeepEqual(layered.StagePriors["plan"], map[string]float64{"reasoning": 1}) || !reflect.DeepEqual(layered.StagePriors["review"], map[string]float64{"coding": 0.6, "reasoning": 0.4}) || len(layered.StagePriors) != 6 {
		t.Fatalf("layered stagePriors = %+v", layered.StagePriors)
	}
	if !reflect.DeepEqual(layered.Lambda, map[string]float64{"default": 0.2, "execute": 0.05, "review": 0.10, "design": 0.12, "plan": 0.15, "research": 0.20, "discover": 0.20}) {
		t.Fatalf("layered lambda = %+v", layered.Lambda)
	}
	if !reflect.DeepEqual(layered.Floor, map[string]float64{"default": 0.35, "execute": 0.6}) {
		t.Fatalf("layered floor = %+v", layered.Floor)
	}
	if !reflect.DeepEqual(layered.OutTokens, map[string]int{"default": 1500, "execute": 9000}) {
		t.Fatalf("layered outTokens = %+v", layered.OutTokens)
	}
	if !reflect.DeepEqual(layered.ScoreOverrides, want.ScoreOverrides) || !reflect.DeepEqual(layered.Aliases, want.Aliases) {
		t.Fatalf("layered scoreOverrides/aliases = %+v / %+v", layered.ScoreOverrides, layered.Aliases)
	}
	layered.Categories["coding"]["coding"] = 0
	layered.StagePriors["plan"]["reasoning"] = 0
	layered.Lambda["execute"] = 0
	if cfg.Router.Categories["coding"]["coding"] != 1 || cfg.Router.StagePriors["plan"]["reasoning"] != 1 || cfg.Router.Lambda["execute"] != 0.05 {
		t.Fatalf("RouterConfig must not alias the user's maps: %+v", cfg.Router)
	}
	if again := cfg.RouterConfig(); again.Lambda["execute"] != 0.05 || again.Categories["coding"]["coding"] != 1 {
		t.Fatalf("RouterConfig must be repeatable: %+v", again)
	}

	minimal := modelconfig.Config{Router: &modelconfig.Router{Enabled: true}}
	layered = minimal.RouterConfig()
	if !layered.Enabled || layered.Decider != "" || *layered.SkipThreshold != 0.75 || *layered.ClassifierWeight != 0.7 || layered.MaxClassifyChars != 2000 || layered.StaleDays != 45 || len(layered.QuotaProviders) != 3 || len(layered.Categories) != 5 || len(layered.StagePriors) != 6 || layered.ScoreOverrides != nil || layered.Aliases != nil || !reflect.DeepEqual(layered.Lambda, modelconfig.DefaultRouter().Lambda) {
		t.Fatalf("a block with only enabled layers every default = %+v", layered)
	}
	if layered.Skip() != 0.75 || layered.Weight() != 0.7 || layered.ShadowPrice() != 0.02 || layered.Penalty() != 0.05 {
		t.Fatalf("accessors = %v %v %v %v", layered.Skip(), layered.Weight(), layered.ShadowPrice(), layered.Penalty())
	}
	zero := modelconfig.Router{}
	if zero.Skip() != 0.75 || zero.Weight() != 0.7 || zero.ShadowPrice() != 0.02 || zero.Penalty() != 0.05 || zero.LambdaFor("execute") != 0.10 || zero.FloorFor("execute") != 0.5 || zero.OutTokensFor("execute") != 4000 {
		t.Fatalf("accessors on a zero router must fall back to the defaults: %v %v %v %v %v %v %v", zero.Skip(), zero.Weight(), zero.ShadowPrice(), zero.Penalty(), zero.LambdaFor("execute"), zero.FloorFor("execute"), zero.OutTokensFor("execute"))
	}
	explicit := modelconfig.Router{Lambda: map[string]float64{"execute": 0}, Floor: map[string]float64{"execute": 0}, OutTokens: map[string]int{"execute": 0}}
	if explicit.LambdaFor("execute") != 0 || explicit.FloorFor("execute") != 0 || explicit.OutTokensFor("execute") != 0 {
		t.Fatalf("explicit zero entries must win: %v %v %v", explicit.LambdaFor("execute"), explicit.FloorFor("execute"), explicit.OutTokensFor("execute"))
	}
}

func TestLoadRouterOverrideBeatsFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"router":{"enabled":true,"decider":"zai/file-flash","lambda":{"plan":0.4}}}`)
	cfg, err := modelconfig.Load(dir, json.RawMessage(`{"router":{"enabled":true,"decider":"zai/override-flash"}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	want := &modelconfig.Router{Enabled: true, Decider: "zai/override-flash"}
	if !reflect.DeepEqual(cfg.Router, want) {
		t.Fatalf("Router = %+v, want the override block to replace the file block: %+v", cfg.Router, want)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"router":null}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if cfg.Router == nil || cfg.Router.Decider != "zai/file-flash" {
		t.Fatalf("a null override must keep the file block: %+v", cfg.Router)
	}
}

func TestLoadAbsentRouterLeavesNil(t *testing.T) {
	for _, body := range []string{``, `{}`, `{"roles":{"reviewer":["zai/glm-5.4"]}}`} {
		dir := t.TempDir()
		if body != "" {
			writeFile(t, dir, body)
		}
		cfg, err := modelconfig.Load(dir, nil)
		if err != nil {
			t.Fatalf("Load(%q) err = %v", body, err)
		}
		if cfg.Router != nil {
			t.Fatalf("Load(%q).Router = %+v, want nil", body, cfg.Router)
		}
		if body != "" && body != `{}` && !reflect.DeepEqual(cfg, modelconfig.Config{Roles: map[role.Role][]string{role.Reviewer: {"zai/glm-5.4"}}}) {
			t.Fatalf("the rest of the config must still load: %+v", cfg)
		}
		if body == "" && !reflect.DeepEqual(cfg, modelconfig.Config{}) {
			t.Fatalf("without a file the config has no preferences: %+v", cfg)
		}
	}
}

func TestLoadRouterErrors(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		override string
		wantErr  string
	}{
		{name: "unknown field in the router", file: `{"router":{"bogus":1}}`, wantErr: `workflow-models.json: json: unknown field "bogus"`},
		{name: "unknown field in the override router", override: `{"router":{"enabled":true,"skip":1}}`, wantErr: `models: json: unknown field "skip"`},
		{name: "wrong type in the router", file: `{"router":{"skipThreshold":"high"}}`, wantErr: `workflow-models.json: json: cannot unmarshal string`},
		{name: "decider without a provider", file: `{"router":{"decider":"glm-5.3-flash"}}`, wantErr: `workflow-models.json: router: decider: must be provider/id with both parts non-empty`},
		{name: "a disabled router without a decider", file: `{"router":{"staleDays":3}}`, wantErr: ``},
		{name: "a decider the user adds", file: `{"router":{"enabled":false,"decider":"zai/glm-5.3-flash"}}`, wantErr: ``},
		{name: "decider without an id", file: `{"router":{"decider":"zai/"}}`, wantErr: `workflow-models.json: router: decider: must be provider/id with both parts non-empty`},
		{name: "decider missing on an enabled router", override: `{"router":{"enabled":true}}`, wantErr: `models: router: decider: must name an available decision model as provider/id`},
		{name: "prior summing to 0.9", file: `{"router":{"decider":"zai/x","stagePriors":{"plan":{"reasoning":0.5,"language":0.4}}}}`, wantErr: `workflow-models.json: router: stagePriors.plan: weights sum to 0.9, want 1`},
		{name: "prior summing to 1.02", file: `{"router":{"decider":"zai/x","stagePriors":{"plan":{"reasoning":0.62,"language":0.4}}}}`, wantErr: `workflow-models.json: router: stagePriors.plan: weights sum to 1.02, want 1`},
		{name: "prior within tolerance", file: `{"router":{"decider":"zai/x","stagePriors":{"plan":{"reasoning":0.605,"language":0.4}}}}`, wantErr: ``},
		{name: "prior with an unknown label", file: `{"router":{"decider":"zai/x","stagePriors":{"plan":{"bogus":1}}}}`, wantErr: `workflow-models.json: router: stagePriors.plan: unknown label "bogus"`},
		{name: "prior using a label added by the user", file: `{"router":{"decider":"zai/x","categories":{"bogus":{"coding":1}},"stagePriors":{"plan":{"bogus":1}}}}`, wantErr: ``},
		{name: "negative prior weight", file: `{"router":{"decider":"zai/x","stagePriors":{"plan":{"reasoning":1.5,"language":-0.5}}}}`, wantErr: `workflow-models.json: router: stagePriors.plan.language: -0.5 is negative or not finite`},
		{name: "negative lambda", file: `{"router":{"decider":"zai/x","lambda":{"execute":-0.1}}}`, wantErr: `workflow-models.json: router: lambda.execute: -0.1 is negative or not finite`},
		{name: "negative floor", file: `{"router":{"decider":"zai/x","floor":{"execute":-1}}}`, wantErr: `workflow-models.json: router: floor.execute: -1 is negative or not finite`},
		{name: "negative outTokens", file: `{"router":{"decider":"zai/x","outTokens":{"execute":-5}}}`, wantErr: `workflow-models.json: router: outTokens.execute: -5 is negative`},
		{name: "skip threshold above one", file: `{"router":{"decider":"zai/x","skipThreshold":1.5}}`, wantErr: `workflow-models.json: router: skipThreshold: 1.5 is outside its range`},
		{name: "negative classifier weight", file: `{"router":{"decider":"zai/x","classifierWeight":-0.1}}`, wantErr: `workflow-models.json: router: classifierWeight: -0.1 is outside its range`},
		{name: "classifier weight above one", file: `{"router":{"decider":"zai/x","classifierWeight":2}}`, wantErr: `workflow-models.json: router: classifierWeight: 2 is outside its range`},
		{name: "negative shadow price", file: `{"router":{"decider":"zai/x","quotaShadowPrice":-1}}`, wantErr: `workflow-models.json: router: quotaShadowPrice: -1 is outside its range`},
		{name: "negative maxClassifyChars", file: `{"router":{"decider":"zai/x","maxClassifyChars":-1}}`, wantErr: `workflow-models.json: router: maxClassifyChars: -1 is negative`},
		{name: "negative staleDays", file: `{"router":{"decider":"zai/x","staleDays":-3}}`, wantErr: `workflow-models.json: router: staleDays: -3 is negative`},
		{name: "empty open-weight provider", file: `{"router":{"openWeightProviders":[""]}}`, wantErr: `openWeightProviders: entries must not be empty`},
		{name: "empty class pattern", file: `{"router":{"modelClasses":{"":"open"}}}`, wantErr: `modelClasses: pattern must not be empty`},
		{name: "bad class", file: `{"router":{"modelClasses":{"foo/*":"other"}}}`, wantErr: `modelClasses.foo/*: "other" is not open or proprietary`},
		{name: "empty tier pattern", file: `{"router":{"tiers":{"":"light"}}}`, wantErr: `tiers: pattern must not be empty`},
		{name: "bad tier", file: `{"router":{"tiers":{"*":"other"}}}`, wantErr: `tiers.*: unknown tier "other"`},
		{name: "bad ceiling", file: `{"router":{"maxTier":{"execute":"other"}}}`, wantErr: `maxTier.execute: unknown tier "other"`},
		{name: "empty quota provider", file: `{"router":{"decider":"zai/x","quotaProviders":["antigravity",""]}}`, wantErr: `workflow-models.json: router: quotaProviders: entries must not be empty`},
		{name: "negative category weight", file: `{"router":{"decider":"zai/x","categories":{"coding":{"coding":-0.8,"agentic_coding":1.8}}}}`, wantErr: `workflow-models.json: router: categories.coding.coding: -0.8 is negative or not finite`},
		{name: "score override key without a provider", file: `{"router":{"decider":"zai/x","scoreOverrides":{"glm-5.4":{"coding":80}}}}`, wantErr: `workflow-models.json: router: scoreOverrides: must be provider/id with both parts non-empty`},
		{name: "negative score override", file: `{"router":{"decider":"zai/x","scoreOverrides":{"zai/glm-5.4":{"coding":-80}}}}`, wantErr: `workflow-models.json: router: scoreOverrides.zai/glm-5.4.coding: -80 is negative or not finite`},
		{name: "alias key without a provider", file: `{"router":{"decider":"zai/x","aliases":{"glm-5.4":"glm-5.4"}}}`, wantErr: `workflow-models.json: router: aliases: must be provider/id with both parts non-empty`},
		{name: "empty alias", file: `{"router":{"decider":"zai/x","aliases":{"zai/glm-5.4":""}}}`, wantErr: `workflow-models.json: router: aliases.zai/glm-5.4: must not be empty`},
		{name: "a disabled router is still validated", file: `{"router":{"enabled":false,"decider":"glm"}}`, wantErr: `workflow-models.json: router: decider: must be provider/id with both parts non-empty`},
		{name: "unknown nested primary field", file: `{"router":{"decider":"zai/x","primary":{"enabled":true,"followupThreshold":0.5}}}`, wantErr: `workflow-models.json: json: unknown field "followupThreshold"`},
		{name: "primary threshold above one", file: `{"router":{"decider":"zai/x","primary":{"stage":1.2}}}`, wantErr: `workflow-models.json: router: primary.stage: 1.2 is outside its range`},
		{name: "primary start negative", file: `{"router":{"decider":"zai/x","primary":{"start":-0.1}}}`, wantErr: `workflow-models.json: router: primary.start: -0.1 is outside its range`},
		{name: "primary veto not finite", file: `{"router":{"decider":"zai/x","primary":{"veto":1e400}}}`, wantErr: `router.primary.veto of type float64`},
		{name: "primary timeout too small", file: `{"router":{"decider":"zai/x","primary":{"timeoutMs":50}}}`, wantErr: `workflow-models.json: router: primary.timeoutMs: 50 is outside its range`},
		{name: "primary timeout too large", file: `{"router":{"decider":"zai/x","primary":{"timeoutMs":10001}}}`, wantErr: `workflow-models.json: router: primary.timeoutMs: 10001 is outside its range`},
		{name: "primary timeout at the bounds", file: `{"router":{"decider":"zai/x","primary":{"timeoutMs":200}}}`, wantErr: ``},
		{name: "primary timeout at the top", file: `{"router":{"decider":"zai/x","primary":{"timeoutMs":10000}}}`, wantErr: ``},
		{name: "primary stage switch as a number", file: `{"router":{"decider":"zai/x","primary":{"stageSwitch":1}}}`, wantErr: `router.primary.stageSwitch of type bool`},
		{name: "retry floor step above one", file: `{"router":{"decider":"zai/x","retryFloorStep":1.5}}`, wantErr: `workflow-models.json: router: retryFloorStep: 1.5 is outside its range`},
		{name: "retry floor step negative", file: `{"router":{"decider":"zai/x","retryFloorStep":-0.05}}`, wantErr: `workflow-models.json: router: retryFloorStep: -0.05 is outside its range`},
		{name: "worker candidate without a provider", file: `{"router":{"decider":"zai/x","workerCandidates":["zai/glm-5.4","glm-5.4"]}}`, wantErr: `workflow-models.json: router: workerCandidates: must be provider/id with both parts non-empty`},
		{name: "empty worker candidate", file: `{"router":{"decider":"zai/x","workerCandidates":[""]}}`, wantErr: `workflow-models.json: router: workerCandidates: must be provider/id with both parts non-empty`},
		{name: "full primary block", file: `{"router":{"enabled":true,"decider":"zai/x","retryFloorStep":0.05,"workerCandidates":["zai/glm-5.4"],"primary":{"enabled":true,"followup":0.5,"stage":0.9,"start":0.6,"veto":0.95,"stageSwitch":false,"timeoutMs":4000}}}`, wantErr: ``},
		{name: "unknown decider mode", file: `{"router":{"decider":"zai/x","deciderMode":"judge"}}`, wantErr: `workflow-models.json: router: deciderMode: "judge" is not "complete" or "classify"`},
		{name: "clef flash as the classify decider", file: `{"router":{"enabled":true,"decider":"cloudflare-workers-ai/@cf/cloudflare/clef-flash","deciderMode":"classify"}}`, wantErr: ``},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				writeFile(t, dir, tc.file)
			}
			cfg, err := modelconfig.Load(dir, json.RawMessage(tc.override))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Load(file %q) err = %v, want success", tc.file, err)
				}
				if cfg.Router == nil || cfg.Router.Validate() != nil {
					t.Fatalf("Load(file %q).Router = %+v", tc.file, cfg.Router)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load(file %q, override %q) err = %v, want it to contain %q", tc.file, tc.override, err, tc.wantErr)
			}
		})
	}
}

func TestRouterValidateRejectsNonFinite(t *testing.T) {
	for name, router := range map[string]modelconfig.Router{
		"nan lambda":       {Decider: "zai/x", Lambda: map[string]float64{"execute": math.NaN()}},
		"infinite prior":   {Decider: "zai/x", StagePriors: map[string]map[string]float64{"plan": {"reasoning": math.Inf(1)}}},
		"nan skip pointer": {Decider: "zai/x", SkipThreshold: new(math.NaN())},
		"nan retry step":   {Decider: "zai/x", RetryFloorStep: new(math.NaN())},
		"nan primary":      {Decider: "zai/x", Primary: &modelconfig.PrimaryRouter{Followup: new(math.NaN())}},
	} {
		if err := router.Validate(); err == nil {
			t.Errorf("%s: Validate succeeded, want an error", name)
		}
	}
	zero := modelconfig.Router{Decider: "zai/x"}
	if err := zero.Validate(); err != nil {
		t.Fatalf("a router without a primary block must validate: %v", err)
	}
	if err := (modelconfig.Router{Decider: "zai/x", Primary: &modelconfig.PrimaryRouter{TimeoutMs: 199}}).Validate(); err == nil || !strings.Contains(err.Error(), "primary.timeoutMs: 199 is outside its range") {
		t.Fatalf("timeout 199 err = %v", err)
	}
	if err := (modelconfig.Router{Decider: "zai/x", Primary: &modelconfig.PrimaryRouter{TimeoutMs: 0}}).Validate(); err != nil {
		t.Fatalf("timeout 0 means default: %v", err)
	}
}

func TestPrimaryRouterDefaultsAndLayering(t *testing.T) {
	absent := modelconfig.DefaultRouter()
	if absent.Primary != nil || absent.PrimaryEnabled() || absent.RetryFloorStep == nil || *absent.RetryFloorStep != 0.15 || absent.WorkerCandidates != nil {
		t.Fatalf("default router = %+v", absent)
	}
	zero := modelconfig.Router{}
	for name, r := range map[string]modelconfig.Router{"default": absent, "zero": zero, "layered": modelconfig.Config{}.RouterConfig()} {
		if r.PrimaryEnabled() {
			t.Errorf("%s: PrimaryEnabled without a block", name)
		}
		th := r.Thresholds()
		if th != (modelconfig.Thresholds{Followup: 0.40, Stage: 0.85, Start: 0.70, Veto: 0.80, StageSwitch: true, TimeoutMs: 2500}) {
			t.Errorf("%s: Thresholds = %+v", name, th)
		}
		if r.RetryStep() != 0.15 {
			t.Errorf("%s: RetryStep = %v", name, r.RetryStep())
		}
	}
	disabled := modelconfig.Router{Enabled: true, Primary: &modelconfig.PrimaryRouter{}}
	if disabled.PrimaryEnabled() {
		t.Fatal("primary.enabled must be required")
	}
	enabled := modelconfig.Router{Primary: &modelconfig.PrimaryRouter{Enabled: true}}
	if enabled.PrimaryEnabled() {
		t.Fatal("router.enabled must be required too")
	}
	if !(modelconfig.Router{Enabled: true, Primary: &modelconfig.PrimaryRouter{Enabled: true}}).PrimaryEnabled() {
		t.Fatal("both flags on must enable the primary router")
	}

	partial := modelconfig.Router{
		Enabled:          true,
		Decider:          "zai/glm-5.4",
		Primary:          &modelconfig.PrimaryRouter{Enabled: true, Stage: new(0.9), StageSwitch: new(false), TimeoutMs: 4000},
		RetryFloorStep:   new(0.05),
		WorkerCandidates: []string{"zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash"},
	}
	layered := partial.Layered()
	if !layered.PrimaryEnabled() || layered.Primary == nil || !layered.Primary.Enabled || *layered.Primary.Stage != 0.9 || *layered.Primary.Followup != 0.40 || *layered.Primary.Start != 0.70 || *layered.Primary.Veto != 0.80 || *layered.Primary.StageSwitch || layered.Primary.TimeoutMs != 4000 {
		t.Fatalf("layered primary = %+v", layered.Primary)
	}
	if th := layered.Thresholds(); th != (modelconfig.Thresholds{Followup: 0.40, Stage: 0.9, Start: 0.70, Veto: 0.80, StageSwitch: false, TimeoutMs: 4000}) {
		t.Fatalf("layered thresholds = %+v", th)
	}
	if th := partial.Thresholds(); th.Stage != 0.9 || th.Followup != 0.40 || th.StageSwitch || th.TimeoutMs != 4000 {
		t.Fatalf("thresholds must resolve on the raw block too: %+v", th)
	}
	if layered.RetryStep() != 0.05 || !reflect.DeepEqual(layered.WorkerCandidates, partial.WorkerCandidates) || partial.RetryStep() != 0.05 {
		t.Fatalf("layered retry step / candidates = %v %q", layered.RetryStep(), layered.WorkerCandidates)
	}
	layered.WorkerCandidates[0] = "x/y"
	if partial.WorkerCandidates[0] != "zai/glm-5.4" {
		t.Fatal("Layered must clone workerCandidates")
	}
	if err := partial.Validate(); err != nil {
		t.Fatalf("partial.Validate = %v", err)
	}
	explicit := modelconfig.Router{RetryFloorStep: new(float64(0))}
	if explicit.RetryStep() != 0 {
		t.Fatal("an explicit zero retry step must win")
	}

	raw, err := json.Marshal(modelconfig.DefaultRouter())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"retryFloorStep":0.15`, `"workerCandidates":null`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("json lacks %s: %s", want, raw)
		}
		if strings.Contains(string(raw), `"primary"`) {
			t.Errorf("json must omit an absent primary: %s", raw)
		}
	}
	raw, err = json.Marshal(layered)
	if err != nil || !strings.Contains(string(raw), `"primary":{"enabled":true,"followup":0.4,"stage":0.9,"start":0.7,"veto":0.8,"stageSwitch":false,"timeoutMs":4000}`) {
		t.Fatalf("layered json = %s (%v)", raw, err)
	}
	if got := modelconfig.DefaultPrimaryRouter().Thresholds(); got != (modelconfig.Thresholds{Followup: 0.40, Stage: 0.85, Start: 0.70, Veto: 0.80, StageSwitch: true, TimeoutMs: 2500}) {
		t.Fatalf("DefaultPrimaryRouter thresholds = %+v", got)
	}
}

func TestRouterFollowupThresholdDefaultsByDeciderMode(t *testing.T) {
	const clefFlash = "cloudflare-workers-ai/@cf/cloudflare/clef-flash"
	if got := modelconfig.DefaultPrimaryRouter().Thresholds().Followup; got != 0.40 {
		t.Fatalf("DefaultPrimaryRouter followup = %v, want 0.40 (no mode context)", got)
	}
	enabled := &modelconfig.PrimaryRouter{Enabled: true}
	for _, tc := range []struct {
		name   string
		router modelconfig.Router
		want   float64
	}{
		{"complete default", modelconfig.Router{Decider: "zai/x", Primary: enabled}, 0.40},
		{"complete mode spelled out", modelconfig.Router{Decider: "zai/x", DeciderMode: modelconfig.DeciderModeComplete, Primary: enabled}, 0.40},
		{"classify default", modelconfig.Router{Decider: clefFlash, DeciderMode: modelconfig.DeciderModeClassify, Primary: enabled}, 0.85},
		{"classify without a primary block", modelconfig.Router{Decider: clefFlash, DeciderMode: modelconfig.DeciderModeClassify}, 0.85},
		{"classify with an explicit followup", modelconfig.Router{Decider: clefFlash, DeciderMode: modelconfig.DeciderModeClassify, Primary: &modelconfig.PrimaryRouter{Enabled: true, Followup: new(0.4)}}, 0.4},
		{"complete with an explicit followup", modelconfig.Router{Decider: "zai/x", Primary: &modelconfig.PrimaryRouter{Enabled: true, Followup: new(0.85)}}, 0.85},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if th := tc.router.Thresholds(); th.Followup != tc.want || th.Stage != 0.85 || th.Start != 0.70 || th.Veto != 0.80 || !th.StageSwitch || th.TimeoutMs != 2500 {
				t.Errorf("Thresholds = %+v, want followup %v and the other defaults", th, tc.want)
			}
			layered := tc.router.Layered()
			if th := layered.Thresholds(); th.Followup != tc.want {
				t.Errorf("Layered().Thresholds = %+v, want followup %v", th, tc.want)
			}
			if tc.router.Primary == nil {
				if layered.Primary != nil {
					t.Fatalf("Layered must not invent a primary block: %+v", layered.Primary)
				}
			} else if layered.Primary.Followup == nil || *layered.Primary.Followup != tc.want {
				t.Errorf("Layered().Primary.Followup = %v, want %v", layered.Primary.Followup, tc.want)
			}
			if tc.router.Primary != nil && tc.router.Primary.Followup != nil {
				if err := tc.router.Validate(); err != nil {
					t.Errorf("Validate = %v", err)
				}
			}
		})
	}

	dir := t.TempDir()
	const classifyRouterBlock = `"enabled":true,"decider":"` + clefFlash + `","deciderMode":"classify"`
	writeFile(t, dir, `{"router":{`+classifyRouterBlock+`,"primary":{"enabled":true}}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if th := cfg.RouterConfig().Thresholds(); th.Followup != 0.85 {
		t.Fatalf("a file without primary.followup must get the classify default: %+v", th)
	}
	dir = t.TempDir()
	writeFile(t, dir, `{"router":{`+classifyRouterBlock+`,"primary":{"enabled":true,"followup":0.4}}}`)
	cfg, err = modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if th := cfg.RouterConfig().Thresholds(); th.Followup != 0.4 {
		t.Fatalf("an explicit primary.followup must win over the classify default: %+v", th)
	}
}

func TestRouterDeciderModeLayersPerField(t *testing.T) {
	if modelconfig.DefaultRouter().DeciderMode != "" || modelconfig.DefaultRouter().ClassifyMode() || (modelconfig.Router{}).ClassifyMode() {
		t.Fatal("the default decider mode is complete")
	}
	if (modelconfig.Router{Decider: "zai/x", DeciderMode: "complete"}).ClassifyMode() {
		t.Fatal("deciderMode complete must not classify")
	}
	if !(modelconfig.Router{Decider: "cloudflare-workers-ai/@cf/cloudflare/clef-flash", DeciderMode: "classify"}).ClassifyMode() {
		t.Fatal("deciderMode classify must classify")
	}
	for _, mode := range []string{"", "complete", "classify"} {
		if err := (modelconfig.Router{Decider: "zai/x", DeciderMode: mode}).Validate(); err != nil {
			t.Fatalf("Validate(deciderMode %q) = %v", mode, err)
		}
	}
	for _, mode := range []string{"judge", "Classify", "classify "} {
		err := (modelconfig.Router{Decider: "zai/x", DeciderMode: mode}).Validate()
		if err == nil || err.Error() != `deciderMode: "`+mode+`" is not "complete" or "classify"` {
			t.Fatalf("Validate(deciderMode %q) = %v", mode, err)
		}
	}

	dir := t.TempDir()
	writeFile(t, dir, `{"router":{"enabled":true,"decider":"zai/file-flash","deciderMode":"classify","lambda":{"plan":0.4}}}`)
	cfg, err := modelconfig.Load(dir, json.RawMessage(`{"router":{"enabled":true,"decider":"zai/override-flash","deciderMode":"complete"}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	want := &modelconfig.Router{Enabled: true, Decider: "zai/override-flash", DeciderMode: "complete"}
	if !reflect.DeepEqual(cfg.Router, want) {
		t.Fatalf("Router = %+v, want the override block: %+v", cfg.Router, want)
	}
	layered := cfg.RouterConfig()
	if layered.Decider != "zai/override-flash" || layered.DeciderMode != "complete" || layered.ClassifyMode() {
		t.Fatalf("layered decider = %q %q", layered.Decider, layered.DeciderMode)
	}
	cfg, err = modelconfig.Load(dir, nil)
	if err != nil || cfg.Router == nil || cfg.Router.DeciderMode != "classify" || !cfg.Router.ClassifyMode() {
		t.Fatalf("file block = %+v, %v", cfg.Router, err)
	}
	raw, err := json.Marshal(cfg.Router)
	if err != nil || !strings.Contains(string(raw), `"deciderMode":"classify"`) {
		t.Fatalf("json = %s (%v), want deciderMode", raw, err)
	}
	if raw, err := json.Marshal(modelconfig.DefaultRouter()); err != nil || strings.Contains(string(raw), "deciderMode") {
		t.Fatalf("the default must omit deciderMode: %s (%v)", raw, err)
	}
	clef := modelconfig.Config{}
	clef.Router = &modelconfig.Router{Enabled: true, Decider: "cloudflare-workers-ai/@cf/cloudflare/clef-flash", DeciderMode: "classify"}
	if err := clef.Validate(); err != nil {
		t.Fatalf("a Clef-flash decider must validate: %v", err)
	}
	provider, id, _ := strings.Cut(clef.RouterConfig().Decider, "/")
	if provider != "cloudflare-workers-ai" || id != "@cf/cloudflare/clef-flash" {
		t.Fatalf("the decider key must split on the first slash: %q %q", provider, id)
	}
}
