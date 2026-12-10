package router

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

func rankAll(cfg modelconfig.Router, snap Snapshot, stage string, dist map[string]float64, cands []Candidate, est Estimate) []Scored {
	out, _, _ := rankCapped(cfg, snap, stage, dist, cands, est)
	return out
}

var livebenchCategories = []string{"reasoning", "coding", "long_agentic", "browser", "data_analysis", "research", "design"}

func uniform(v float64) map[string]float64 {
	out := make(map[string]float64, len(livebenchCategories))
	for _, category := range livebenchCategories {
		out[category] = v
	}
	return out
}

func coderRow() map[string]float64 {
	out := uniform(50)
	out["coding"], out["long_agentic"] = 90, 90
	return out
}

func testSnapshot() Snapshot {
	return Snapshot{
		Release: "2025-01-01",
		Fetched: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		P10:     uniform(50),
		P90:     uniform(90),
		Models: map[string]map[string]float64{
			"strong":   uniform(90),
			"cheap":    uniform(70),
			"weak":     uniform(52),
			"allround": uniform(75),
			"coder":    coderRow(),
			"partial":  {"coding": 90},
		},
	}
}

func priced(key string, in, out float64) Candidate {
	return Candidate{Key: key, Info: ports.ModelInfo{CostIn: in, CostOut: out, ContextWindow: 200000}, HasInfo: true}
}

func near(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func assertOrder(t *testing.T, ranked []Scored, want ...string) {
	t.Helper()
	var got []string
	for _, s := range ranked {
		got = append(got, s.Key)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v (%+v)", got, want, ranked)
	}
}

func byKey(ranked []Scored, key string) Scored {
	for _, s := range ranked {
		if s.Key == key {
			return s
		}
	}
	return Scored{}
}

func TestResolveName(t *testing.T) {
	snap := Snapshot{Models: map[string]map[string]float64{}}
	for _, name := range []string{"llama-x", "claude-haiku-4-5", "gpt-oss", "kimi-k2", "exact-preview", "exact", "dated", "release", "alias"} {
		snap.Models[name] = uniform(90)
	}
	cfg := testRouter()
	cfg.Aliases = map[string]string{"x/exact": "alias", "x/kimi-k2": "missing"}
	for _, tc := range []struct {
		key, want string
		known     bool
	}{
		{"@cf/meta/llama-x", "llama-x", true},
		{"anthropic/claude-haiku-4-5-20251001", "claude-haiku-4-5", true},
		{"ollama/gpt-oss:120b", "gpt-oss", true},
		{"x/Kimi-K2", "kimi-k2", true},
		{"x/exact-preview", "exact-preview", true},
		{"x/exact", "alias", true},
		{"x/kimi-k2", "kimi-k2", true},
		{"x/dated-2025-10-01", "dated", true},
		{"x/release-latest", "release", true},
		{"x/release-highspeed", "release", true},
		{"x/release-preview", "release", true},
		{"x/unknown", "unknown", false},
	} {
		t.Run(tc.key, func(t *testing.T) {
			name, known := resolveName(cfg, snap, tc.key, nameIndex(snap))
			if name != tc.want || known != tc.known {
				t.Fatalf("ResolveName = %q, %v", name, known)
			}
			ranked := rankAll(cfg, snap, "review", map[string]float64{"coding": 1}, []Candidate{{Key: tc.key}}, Estimate{})
			if ranked[0].Known != tc.known || (tc.known && !near(ranked[0].Q, 0.9)) {
				t.Fatalf("resolved quality = %+v", ranked)
			}
		})
	}
}

func TestRankTierCeilings(t *testing.T) {
	for _, tc := range []struct {
		stage, cap string
		want       modelconfig.Tier
		outcome    ceilingOutcome
	}{
		{"execute", "", modelconfig.TierStandard, ceilingApplied},
		{"discover", "", modelconfig.TierStandard, ceilingApplied},
		{"review", "", modelconfig.TierFrontier, ceilingNone},
		{"execute", "light", modelconfig.TierLight, ceilingApplied},
	} {
		t.Run(tc.stage+tc.cap, func(t *testing.T) {
			cfg := testRouter()
			if tc.cap != "" {
				cfg.MaxTier[tc.stage] = tc.cap
			}
			cfg.Aliases = map[string]string{"x/gpt-6": "strong", "x/kimi-k3": "allround", "x/gpt-5-mini": "cheap"}
			ranked, outcome, _ := rankCapped(cfg, testSnapshot(), tc.stage, map[string]float64{"coding": 1}, []Candidate{{Key: "x/gpt-6"}, {Key: "x/kimi-k3"}, {Key: "x/gpt-5-mini"}}, Estimate{})
			if ranked[0].Tier != tc.want || outcome != tc.outcome {
				t.Fatalf("ranked = %+v, outcome = %v", ranked, outcome)
			}
		})
	}
}

func TestRankLambdaShiftsThePickTowardTheCheaperModel(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	cands := []Candidate{priced("prov/strong", 2, 8), priced("prov/cheap", 0.2, 1)}
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}

	cfg.Lambda["plan"] = 0.1
	low := rankAll(cfg, snap, "plan", dist, cands, est)
	assertOrder(t, low, "prov/strong", "prov/cheap")
	strong, cheap := byKey(low, "prov/strong"), byKey(low, "prov/cheap")
	if strong.Q != 1 || cheap.Q != 0.5 || !strong.Known || !cheap.Known {
		t.Fatalf("quality = %+v / %+v, want 1 and 0.5", strong, cheap)
	}
	if !near(strong.C, 0.0105) || !near(cheap.C, 0.00126) {
		t.Fatalf("cost = %v / %v, want 0.0105 and 0.00126", strong.C, cheap.C)
	}
	reference := (0.0105 + 0.00126) / 2
	if !near(strong.U, 1-0.1*math.Log10(0.0105/reference)) || !near(cheap.U, 0.5-0.1*math.Log10(0.00126/reference)) {
		t.Fatalf("utility = %v / %v, want Q - 0.1*log10(C/Cref)", strong.U, cheap.U)
	}

	cfg.Lambda["plan"] = 0.15
	assertOrder(t, rankAll(cfg, snap, "plan", dist, cands, est), "prov/strong", "prov/cheap")

	cfg.Lambda["plan"] = 1
	assertOrder(t, rankAll(cfg, snap, "plan", dist, cands, est), "prov/cheap", "prov/strong")

	cfg.Lambda["plan"] = 0
	flat := rankAll(cfg, snap, "plan", dist, cands, est)
	assertOrder(t, flat, "prov/strong", "prov/cheap")
	if flat[0].U != 1 || flat[1].U != 0.5 {
		t.Fatalf("lambda 0 must rank by quality alone: %+v", flat)
	}
}

func TestRankUsesStageLambdaFloorAndOutputTokens(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	cands := []Candidate{priced("prov/strong", 10, 40), priced("prov/cheap", 0.01, 0.04)}
	dist := map[string]float64{"coding": 1}

	for stage, wantFirst := range map[string]string{"execute": "prov/strong", "review": "prov/strong", "design": "prov/strong", "plan": "prov/strong", "unknown": "prov/strong", "research": "prov/cheap", "discover": "prov/cheap"} {
		ranked := rankAll(cfg, snap, stage, dist, cands, Estimate{InTokens: cfg.OutTokensFor(stage), OutTokens: cfg.OutTokensFor(stage)})
		if ranked[0].Key != wantFirst {
			t.Errorf("%s: first = %s, want %s (%+v)", stage, ranked[0].Key, wantFirst, ranked)
		}
	}
	if cfg.LambdaFor("research") != 0.20 || cfg.LambdaFor("unknown") != 0.15 || cfg.FloorFor("execute") != 0.5 || cfg.FloorFor("plan") != 0.35 {
		t.Fatalf("stage lookups = %v %v %v %v", cfg.LambdaFor("research"), cfg.LambdaFor("unknown"), cfg.FloorFor("execute"), cfg.FloorFor("plan"))
	}
}

func TestRankQualityFloorAndFallback(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	dist := map[string]float64{"coding": 1}
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	cands := []Candidate{priced("prov/strong", 2, 8), priced("prov/weak", 0.1, 0.1)}

	assertOrder(t, rankAll(cfg, snap, "plan", dist, cands, est), "prov/strong")
	if weak := byKey(rankAll(cfg, snap, "plan", dist, cands, est), "prov/weak"); weak.Key != "" {
		t.Fatalf("weak (Q=0.05) must be dropped by the default floor 0.35: %+v", weak)
	}
	if weak := byKey(rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/weak", 0.1, 0.1)}, est), "prov/weak"); weak.Key == "" || !near(weak.Q, 0.05) {
		t.Fatalf("a lone weak model must be kept as the best-quality candidate: %+v", weak)
	}

	medium := []Candidate{priced("prov/cheap", 0.2, 1), priced("prov/weak", 0.1, 0.1), priced("prov/allround", 0.3, 1)}
	cfg.Floor["plan"] = 0.9
	assertOrder(t, rankAll(cfg, snap, "plan", dist, medium, est), "prov/allround")
	delete(cfg.Floor, "plan")
	assertOrder(t, rankAll(cfg, snap, "plan", dist, medium, est), "prov/allround", "prov/cheap")

	cfg.Floor["plan"] = 0
	assertOrder(t, rankAll(cfg, snap, "plan", dist, medium, est), "prov/allround", "prov/cheap", "prov/weak")
}

func TestRankExpectedUtilityUnderUncertainty(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	cands := []Candidate{priced("prov/coder", 1, 1), priced("prov/allround", 1, 1)}
	est := Estimate{InTokens: 1000, OutTokens: 1000}

	sure := rankAll(cfg, snap, "plan", map[string]float64{"coding": 1}, cands, est)
	assertOrder(t, sure, "prov/coder", "prov/allround")
	if !near(sure[0].Q, 1) || !near(sure[1].Q, 0.625) {
		t.Fatalf("sure quality = %+v", sure)
	}

	uncertain := rankAll(cfg, snap, "plan", map[string]float64{"coding": 0.5, "reasoning": 0.5}, cands, est)
	assertOrder(t, uncertain, "prov/allround", "prov/coder")
	if !near(uncertain[0].Q, 0.625) || !near(uncertain[1].Q, 0.5) {
		t.Fatalf("expected quality must average the per-label qualities: %+v", uncertain)
	}
	if !near(uncertain[0].U, 0.625) || !near(uncertain[1].U, 0.5) {
		t.Fatalf("equal costs must leave U = Q: %+v", uncertain)
	}

	weighted := rankAll(cfg, snap, "plan", map[string]float64{"coding": 0.75, "reasoning": 0.25}, cands, est)
	assertOrder(t, weighted, "prov/coder", "prov/allround")
	if !near(weighted[0].Q, 0.75) || !near(weighted[1].Q, 0.625) {
		t.Fatalf("weighted quality = %+v", weighted)
	}

	unnormalized := rankAll(cfg, snap, "plan", map[string]float64{"coding": 2, "reasoning": 2}, cands, est)
	if !near(unnormalized[0].Q, 0.625) || !near(unnormalized[1].Q, 0.5) {
		t.Fatalf("the distribution mass must be normalized: %+v", unnormalized)
	}
}

func TestRankUnknownModelsGetPriorMinusPenalty(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}

	rankedOut := rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/cheap", 0.2, 1), priced("prov/ghost", 0.2, 1)}, est)
	assertOrder(t, rankedOut, "prov/cheap", "prov/ghost")
	ghost := byKey(rankedOut, "prov/ghost")
	if ghost.Known || !near(ghost.Q, 0.45) {
		t.Fatalf("unknown model = %+v, want Q 0.45 and Known false", ghost)
	}

	partial := byKey(rankAll(cfg, snap, "plan", map[string]float64{"coding": 0.5, "reasoning": 0.5}, []Candidate{priced("prov/partial", 0.2, 1)}, est), "prov/partial")
	if !partial.Known || !near(partial.Q, 0.5*1+0.5*0.45) {
		t.Fatalf("partially known model = %+v, want 0.725 with the penalty on the missing label", partial)
	}

	penalized := testRouter()
	*penalized.UnknownPenalty = 0.3
	if got := byKey(rankAll(penalized, snap, "plan", dist, []Candidate{priced("prov/ghost", 0.2, 1)}, est), "prov/ghost"); !near(got.Q, 0.2) {
		t.Fatalf("penalty must be configurable: %+v", got)
	}

	renormalized := byKey(rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/partial", 0.2, 1)}, est), "prov/partial")
	if !renormalized.Known || !near(renormalized.Q, 1) {
		t.Fatalf("a model with only some categories of a label must be scored over the available ones: %+v", renormalized)
	}
}

func TestRankQuotaShadowPriceRisesWithUtilization(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	snap.Models["fresh"], snap.Models["drained"], snap.Models["unknown"] = uniform(90), uniform(90), uniform(90)
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}
	fresh := Candidate{Key: "antigravity/fresh", HasQuota: true, QuotaUtil: 0.1}
	drained := Candidate{Key: "antigravity/drained", HasQuota: true, QuotaUtil: 0.9}
	unknown := Candidate{Key: "antigravity/unknown"}

	ranked := rankAll(cfg, snap, "plan", dist, []Candidate{drained, fresh}, est)
	assertOrder(t, ranked, "antigravity/fresh", "antigravity/drained")
	if !near(ranked[0].C, 0.0005+0.02*0.1) || !near(ranked[1].C, 0.0005+0.02*0.9) {
		t.Fatalf("quota cost = %v / %v, want 0.0025 and 0.0185", ranked[0].C, ranked[1].C)
	}
	reference := (0.0025 + 0.0185) / 2
	if !near(ranked[0].U, 1-0.15*math.Log10(0.0025/reference)) || !near(ranked[1].U, 1-0.15*math.Log10(0.0185/reference)) {
		t.Fatalf("quota utility = %+v", ranked)
	}

	single := rankAll(cfg, snap, "plan", dist, []Candidate{unknown}, est)
	if !near(single[0].C, 0.0005+0.02*0.5) || single[0].U != 1 {
		t.Fatalf("unknown utilization must count as 0.5 and a lone candidate has C = Cref: %+v", single)
	}

	clamped := rankAll(cfg, snap, "plan", dist, []Candidate{{Key: "antigravity/x", HasQuota: true, QuotaUtil: 7}}, est)
	if !near(clamped[0].C, 0.0005+0.02) {
		t.Fatalf("utilization must be clamped to [0,1]: %+v", clamped)
	}

	custom := testRouter()
	*custom.QuotaShadowPrice = 0.1
	if got := rankAll(custom, snap, "plan", dist, []Candidate{fresh}, est); !near(got[0].C, 0.0005+0.1*0.1) {
		t.Fatalf("shadow price must be configurable: %+v", got)
	}
}

func TestRankQuotaCostScalesWithListPrice(t *testing.T) {
	cfg := testRouter()
	cfg.Floor = map[string]float64{modelconfig.DefaultStage: 0}
	snap := testSnapshot()
	snap.Models["kimi-k3.1-pro"], snap.Models["glm-5.4"] = uniform(80), uniform(78)
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}
	kimi := Candidate{Key: "ollama-cloud/kimi-k3.1-pro", HasQuota: true, QuotaUtil: 0.2}
	glm := Candidate{Key: "ollama-cloud/glm-5.4", HasQuota: true, QuotaUtil: 0.2}

	unpriced := rankAll(cfg, snap, "discover", dist, []Candidate{kimi, glm}, est)
	assertOrder(t, unpriced, "ollama-cloud/kimi-k3.1-pro", "ollama-cloud/glm-5.4")
	if !near(unpriced[0].C, unpriced[1].C) {
		t.Fatalf("without list prices quota cost must not depend on the model: %+v", unpriced)
	}

	cands := []Candidate{kimi, glm, priced("zai/kimi-k3.1-pro", 2, 10), priced("zai/glm-5.4", 1.4, 4.4)}
	ranked := rankAll(cfg, snap, "discover", dist, cands, est)
	k, g := byKey(ranked, "ollama-cloud/kimi-k3.1-pro"), byKey(ranked, "ollama-cloud/glm-5.4")
	if !(k.C > g.C) || !near(k.C/g.C, 12/5.8) {
		t.Fatalf("quota cost must scale with the sibling list price: kimi %+v glm %+v", k, g)
	}
	if !(g.U > k.U) {
		t.Fatalf("a slightly stronger but pricier quota model must not outrank the cheaper one: kimi %+v glm %+v", k, g)
	}
}

func TestRankTiesKeepConfigOrder(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}

	assertOrder(t, rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/a", 1, 1), priced("prov/b", 1, 1), priced("prov/c", 1, 1)}, est), "prov/a", "prov/b", "prov/c")
	assertOrder(t, rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/c", 1, 1), priced("prov/b", 1, 1), priced("prov/a", 1, 1)}, est), "prov/c", "prov/b", "prov/a")
	mixed := []Candidate{priced("prov/cheap", 1, 1), priced("prov/strong", 1, 1), priced("prov/cheap", 1, 1)}
	ranked := rankAll(cfg, snap, "plan", dist, mixed, est)
	if ranked[0].Key != "prov/strong" || ranked[1].Key != "prov/cheap" || ranked[2].Key != "prov/cheap" {
		t.Fatalf("equal-quality ties must stay in input order after the better model: %+v", ranked)
	}
}

func TestRankAliasesOverridesAndPrices(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}

	cfg.Aliases = map[string]string{"zai/glm-5.4": "strong", "ollama-cloud/kimi-k2.7-code": "weak"}
	cfg.Floor["plan"] = 0
	aliased := rankAll(cfg, snap, "plan", dist, []Candidate{priced("zai/glm-5.4", 1, 1), priced("ollama-cloud/kimi-k2.7-code", 1, 1)}, est)
	assertOrder(t, aliased, "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code")
	if !near(aliased[0].Q, 1) || !near(aliased[1].Q, 0.05) {
		t.Fatalf("aliases must select the LiveBench row: %+v", aliased)
	}

	cfg.ScoreOverrides = map[string]map[string]float64{"ollama-cloud/kimi-k2.7-code": {"coding": 95}}
	overridden := rankAll(cfg, snap, "plan", dist, []Candidate{priced("zai/glm-5.4", 1, 1), priced("ollama-cloud/kimi-k2.7-code", 1, 1)}, est)
	if !overridden[1].Known || !near(overridden[1].Q, 1) {
		t.Fatalf("an override must win over the aliased row and be normalized like a raw score: %+v", overridden)
	}
	if got := byKey(rankAll(cfg, snap, "plan", map[string]float64{"reasoning": 1}, []Candidate{priced("ollama-cloud/kimi-k2.7-code", 1, 1)}, est), "ollama-cloud/kimi-k2.7-code"); !near(got.Q, 0.05) {
		t.Fatalf("an override for another label must not leak: %+v", got)
	}

	snap.Prices = map[string]Price{"prov/ghost": {In: 2, Out: 8}}
	fromPrices := rankAll(cfg, snap, "plan", dist, []Candidate{{Key: "prov/ghost"}, {Key: "prov/zero", HasInfo: true}}, est)
	assertOrder(t, fromPrices, "prov/ghost", "prov/zero")
	if !near(fromPrices[0].C, 0.0105) || !near(fromPrices[1].C, 0.0105) {
		t.Fatalf("snapshot prices must fill in a model the registry does not price, and zero registry prices mean Cref: %+v", fromPrices)
	}
	if fromPrices[1].U != fromPrices[1].Q || fromPrices[0].U != fromPrices[0].Q {
		t.Fatalf("candidates without a price must take Cref: %+v", fromPrices)
	}
}

func TestRankReferenceCostAndDegeneratePercentiles(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	est := Estimate{InTokens: 1000, OutTokens: 1000}
	dist := map[string]float64{"coding": 1}

	single := rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/strong", 2, 8)}, est)
	if !near(single[0].C, 0.0105) || single[0].U != 1 {
		t.Fatalf("a lone priced model is its own reference: %+v", single)
	}

	unpriced := rankAll(cfg, snap, "plan", dist, []Candidate{{Key: "prov/strong"}, {Key: "prov/cheap"}}, est)
	assertOrder(t, unpriced, "prov/strong", "prov/cheap")
	if unpriced[0].C != 1 || unpriced[1].C != 1 || unpriced[0].U != 1 || unpriced[1].U != 0.5 {
		t.Fatalf("without any priced candidate Cref is 1 and U = Q: %+v", unpriced)
	}

	zeroed := rankAll(cfg, snap, "plan", dist, []Candidate{{Key: "prov/strong", HasInfo: true}}, est)
	if zeroed[0].C != 1 {
		t.Fatalf("zero registry prices on a paid provider mean unknown: %+v", zeroed)
	}

	three := rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/strong", 2, 8), priced("prov/cheap", 0.2, 1), {Key: "prov/allround"}}, est)
	assertOrder(t, three, "prov/strong", "prov/allround", "prov/cheap")
	unknownCost := byKey(three, "prov/allround")
	if !near(unknownCost.C, (0.0105+0.00126)/2) || !near(unknownCost.U, 0.625) {
		t.Fatalf("an unknown cost takes the median of the known costs: %+v", three)
	}

	flat := testSnapshot()
	flat.P90 = uniform(50)
	if got := rankAll(cfg, flat, "plan", dist, []Candidate{priced("prov/cheap", 1, 1)}, est); !near(got[0].Q, 0.7) {
		t.Fatalf("degenerate percentiles must fall back to score/100: %+v", got)
	}
	missing := testSnapshot()
	missing.P10, missing.P90 = nil, nil
	if got := rankAll(cfg, missing, "plan", dist, []Candidate{priced("prov/cheap", 1, 1)}, est); !near(got[0].Q, 0.7) {
		t.Fatalf("missing percentiles must fall back to score/100: %+v", got)
	}

	mixed := rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/strong", 2, 8), priced("prov/cheap", 0.2, 1), {Key: "antigravity/a", HasQuota: true, QuotaUtil: 0.5}}, est)
	assertOrder(t, mixed, "prov/strong", "prov/cheap", "antigravity/a")
	if !near(byKey(mixed, "antigravity/a").C, 0.0105) || !near(byKey(mixed, "prov/strong").C, 0.0105) || !near(byKey(mixed, "prov/cheap").C, 0.00126) {
		t.Fatalf("costs = %+v", mixed)
	}
	if !near(mixed[0].U, 1) || !near(mixed[2].U, 0.45) {
		t.Fatalf("the quota shadow price joins the reference median: %+v", mixed)
	}
}

func TestRankContextWindowFilter(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	dist := map[string]float64{"coding": 1}
	big := priced("prov/strong", 1, 1)
	small := priced("prov/cheap", 1, 1)
	small.Info.ContextWindow = 2000

	ranked := rankAll(cfg, snap, "plan", dist, []Candidate{small, big}, Estimate{InTokens: 1500, OutTokens: 1500})
	assertOrder(t, ranked, "prov/strong")
	if got := rankAll(cfg, snap, "plan", dist, []Candidate{small}, Estimate{InTokens: 1500, OutTokens: 1500}); len(got) != 1 || got[0].Key != "prov/cheap" {
		t.Fatalf("a context filter that would drop everything keeps the candidates: %+v", got)
	}
	assertOrder(t, rankAll(cfg, snap, "plan", dist, []Candidate{small, big}, Estimate{InTokens: 1000, OutTokens: 1000}), "prov/strong", "prov/cheap")
	unknown := Candidate{Key: "prov/cheap"}
	assertOrder(t, rankAll(cfg, snap, "plan", dist, []Candidate{unknown, big}, Estimate{InTokens: 9000, OutTokens: 1000}), "prov/strong", "prov/cheap")

	cfg.Floor["plan"] = 0.5
	both := rankAll(cfg, snap, "plan", dist, []Candidate{small, Candidate{Key: "prov/weak"}}, Estimate{InTokens: 1500, OutTokens: 1500})
	assertOrder(t, both, "prov/cheap")
}

func TestRankClampsExtremeScores(t *testing.T) {
	cfg := testRouter()
	snap := testSnapshot()
	snap.Models["beyond"] = uniform(150)
	snap.Models["below"] = uniform(0)
	dist := map[string]float64{"coding": 1}
	cfg.Floor["plan"] = 0
	ranked := rankAll(cfg, snap, "plan", dist, []Candidate{priced("prov/beyond", 1, 1), priced("prov/below", 1, 1)}, Estimate{})
	assertOrder(t, ranked, "prov/beyond", "prov/below")
	if !near(ranked[0].Q, 1) || !near(ranked[1].Q, 0) {
		t.Fatalf("quality must be clamped to [0,1]: %+v", ranked)
	}
}

func TestRankWithoutCandidatesKeepsTheFloorSafe(t *testing.T) {
	cfg := testRouter()
	if got := rankAll(cfg, testSnapshot(), "execute", map[string]float64{"agentic": 1}, nil, Estimate{InTokens: 10, OutTokens: 10}); len(got) != 0 {
		t.Fatalf("Rank without candidates = %+v", got)
	}
	if got := rankAll(cfg, testSnapshot(), "execute", nil, []Candidate{priced("prov/strong", 1, 1)}, Estimate{}); len(got) != 1 || got[0].Key != "prov/strong" || !near(got[0].Q, 0.45) {
		t.Fatalf("an empty distribution must still rank every candidate at the unknown prior: %+v", got)
	}
}

func TestDominated(t *testing.T) {
	scored := []Scored{
		{Key: "a", Q: 0.9, C: 0.01},
		{Key: "b", Q: 0.8, C: 0.02},
		{Key: "c", Q: 0.7, C: 0.001},
		{Key: "d", Q: 0.8, C: 0.02},
		{Key: "e", Q: 0.8, C: 0.03},
	}
	if got := Dominated(scored); !slices.Equal(got, []string{"b", "d", "e"}) {
		t.Fatalf("Dominated = %q, want [b d e]: a beats b, d and e on both axes, c is the cheapest", got)
	}
	if got := Dominated(nil); got != nil {
		t.Fatalf("Dominated(nil) = %q", got)
	}
	if got := Dominated(scored[2:3]); got != nil {
		t.Fatalf("a lone candidate is never dominated: %q", got)
	}
}

func TestModelNameAndProvider(t *testing.T) {
	cfg := modelconfig.Router{Aliases: map[string]string{"zai/glm-5.4": "glm-5.4", "empty/x": ""}}
	if ModelName(cfg, "zai/glm-5.4") != "glm-5.4" || ModelName(cfg, "empty/x") != "x" || ModelName(cfg, "ollama-cloud/mimo-v2.6-flash") != "mimo-v2.6-flash" || ModelName(cfg, "bare") != "bare" {
		t.Fatal("ModelName mismatch")
	}
	if availability.ProviderOf("antigravity/gemini-4-carbon-medium") != "antigravity" || availability.ProviderOf("bare") != "bare" || availability.ProviderOf("") != "" {
		t.Fatal("ProviderOf mismatch")
	}
}
