package router

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

func testRouter() modelconfig.Router {
	router := modelconfig.DefaultRouter()
	router.Decider = "zai/glm-5.3-flash"
	return router
}

var fixedNow = time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)

func writeSnapshot(t *testing.T, snap Snapshot) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), SnapshotName)
	writeSnapshotFile(t, path, snap)
	return path
}

func writeSnapshotFile(t *testing.T, path string, snap Snapshot) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func keys(ranked []Scored) []string {
	var out []string
	for _, s := range ranked {
		out = append(out, s.Key)
	}
	return out
}

func TestOrderLoggedTierRegression(t *testing.T) {
	input := []string{
		"openai-codex/gpt-6.2-astra", "openai-codex/gpt-6-astra", "openai-codex/gpt-6.2-sol",
		"opencode-go/minimax-m4", "opencode-go/qwen4-max", "ollama-cloud/kimi-k3.1-pro",
		"opencode-go/glm-5.4", "opencode-go/grok-4.7", "opencode-go/kimi-k3.1-pro", "zai/glm-5.4",
		"opencode-go/gemini-4-argon",
	}
	for _, tc := range []struct {
		stage       string
		weak, retry bool
		want        modelconfig.Tier
		note        string
	}{
		{"execute", false, false, modelconfig.TierStandard, "tier ceiling standard for execute"},
		{"review", false, false, modelconfig.TierFrontier, ""},
		{"execute", true, false, modelconfig.TierFrontier, "allowing higher tiers"},
		{"execute", false, true, modelconfig.TierFrontier, ""},
	} {
		t.Run(tc.stage+tc.note, func(t *testing.T) {
			cfg := testRouter()
			snap := testSnapshot()
			snap.Fetched = fixedNow
			for i, key := range input {
				score := 82.0
				if tc.weak {
					score = 52
				}
				if cfg.Traits(key).Tier == modelconfig.TierFrontier {
					score = 90 - float64(i)*0.1
				}
				snap.Models[ModelName(cfg, key)] = uniform(score)
			}
			cfg.DataPath = writeSnapshot(t, snap)
			if tc.retry {
				esc := NewEscalator()
				esc.Record("task", "opencode-go/kimi-k3.1-pro")
				cfg, _, _ = esc.Prepare(cfg, "task", tc.stage, input)
				if cfg.MaxTierFor(tc.stage) != modelconfig.TierFrontier {
					t.Fatal("retry did not lift ceiling")
				}
			}
			d := Order(context.Background(), Deps{Cfg: cfg, Now: func() time.Time { return fixedNow }}, tc.stage, "implement", input)
			order := ApplyOrder(input, d, nil)
			if len(order) == 0 || cfg.Traits(order[0]).Tier != tc.want {
				t.Fatalf("order = %v", order)
			}
			if tc.want == modelconfig.TierFrontier && order[0] != input[0] {
				t.Fatalf("astra should win: %v", order)
			}
			if tc.want == modelconfig.TierStandard {
				frontier := false
				for _, key := range order {
					if cfg.Traits(key).Tier == modelconfig.TierFrontier {
						frontier = true
					} else if frontier {
						t.Fatalf("standard after frontier: %v", order)
					}
				}
			}
			for _, key := range []string{"opencode-go/grok-4.7", "opencode-go/gemini-4-argon"} {
				if slices.Contains(order, key) || !slices.Contains(d.Excluded, key) || !strings.Contains(strings.Join(d.Notes, "\n"), key) {
					t.Fatalf("exclusion missing: %+v", d)
				}
			}
			if !strings.Contains(strings.Join(d.Notes, "\n"), tc.note) {
				t.Fatalf("notes = %v", d.Notes)
			}
		})
	}
}

func TestOrderExclusionsWithoutUsableSnapshot(t *testing.T) {
	for _, broken := range []bool{false, true} {
		cfg := testRouter()
		cfg.DataPath = filepath.Join(t.TempDir(), "snapshot.json")
		if broken {
			if err := os.WriteFile(cfg.DataPath, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		input := []string{"opencode-go/grok-4.7", "opencode-go/kimi-k3"}
		d := Order(context.Background(), Deps{Cfg: cfg}, "execute", "", input)
		if !slices.Equal(d.Excluded, input[:1]) || len(d.Notes) != 2 || !strings.Contains(d.Notes[0], modelconfig.IneligibleProprietary) {
			t.Fatalf("decision = %+v", d)
		}
		for _, demote := range []map[string]bool{nil, {input[0]: true}} {
			d.Ranked = []Scored{{Key: input[0]}}
			if got := ApplyOrder(input, d, demote); !slices.Equal(got, input[1:]) {
				t.Fatalf("excluded key returned: %v", got)
			}
		}
	}
}

func TestOrderUnscored(t *testing.T) {
	const unknown = "ollama-cloud/ergo"
	for _, tc := range []struct {
		name          string
		floor         float64
		input, ranked []string
	}{
		{"execute floor", 0.5, []string{unknown, "x/strong"}, []string{"x/strong"}},
		{"high utility unknown", 0, []string{unknown, "x/weak"}, []string{"x/weak", unknown}},
		{"only unknown", 0.5, []string{unknown}, []string{unknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testRouter()
			cfg.Unscored = modelconfig.UnscoredDrop
			cfg.Floor["execute"] = tc.floor
			cfg.DataPath = writeSnapshot(t, testSnapshot())
			d := Order(context.Background(), Deps{Cfg: cfg}, "execute", "", tc.input)
			assertOrder(t, d.Ranked, tc.ranked...)
			if !slices.Equal(d.Unscored, []string{unknown}) || !d.DropUnscored || !slices.Contains(d.Notes, "router: unscored (not in LiveBench; tried last): "+unknown) || !slices.Contains(d.Notes, "router: unclassified family on open-weight-only provider (allowed): "+unknown) || slices.Contains(d.Notes, "router: unscored=drop ignored; no scored candidates remain") != (len(tc.input) == 1) {
				t.Fatalf("decision = %+v", d)
			}
			if tc.floor == 0 && d.Ranked[1].U <= d.Ranked[0].U {
				t.Fatalf("expected higher unknown utility: %v", d.Ranked)
			}
		})
	}
}

func TestOrderUnscoredDemotesWindowMisfit(t *testing.T) {
	const x, y = "x/deep", "x/wide"
	deep := func(window int) Candidate {
		return Candidate{Key: x, Info: ports.ModelInfo{CostIn: 1, ContextWindow: window}, HasInfo: true}
	}
	wide := Candidate{Key: y, Info: ports.ModelInfo{CostIn: 2}, HasInfo: true}
	for _, tc := range []struct {
		name   string
		cands  []Candidate
		est    Estimate
		want   []string
		higher string
	}{
		{"misfit last", []Candidate{deep(1000), wide}, Estimate{InTokens: 5000}, []string{y, x}, ""},
		{"fitting keeps utility", []Candidate{deep(0), wide}, Estimate{InTokens: 5000}, []string{x, y}, x},
		{"no need keeps order", []Candidate{deep(1000), wide}, Estimate{}, []string{x, y}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ranked, _, unknown := rankCapped(testRouter(), Snapshot{}, "plan", map[string]float64{"coding": 1}, tc.cands, tc.est)
			if tc.higher != "" && byKey(ranked, x).U <= byKey(ranked, y).U {
				t.Fatalf("expected %s to have the higher utility: %+v", x, ranked)
			}
			if !slices.Equal(unknown, tc.want) {
				t.Fatalf("unknown = %v, want %v", unknown, tc.want)
			}
			d := Decision{Ranked: ranked, Unscored: unknown}
			if got := ApplyOrder([]string{x, y}, d, nil); !slices.Equal(got, tc.want) {
				t.Fatalf("ApplyOrder = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOrderDegradesWithoutASnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	models := newScripted(`{"c":"coding","p":1}`)
	deps := Deps{Cfg: testRouter(), Models: models, AgentDir: dir, Now: func() time.Time { return fixedNow }}

	decision := Order(ctx, deps, "plan", "Explain the parser", []string{"zai/glm-5.4", "antigravity/gemini-4-carbon-medium"})
	if decision.Unscored != nil || decision.DropUnscored || decision.Ranked != nil || decision.Dist != nil || decision.Source != "" {
		t.Fatalf("a missing snapshot must leave the order alone: %+v", decision)
	}
	if len(decision.Notes) != 1 || !strings.HasPrefix(decision.Notes[0], "router: LiveBench snapshot missing at "+filepath.Join(dir, SnapshotName)+"; keeping the configured order") {
		t.Fatalf("notes = %q, want exactly one missing-snapshot note", decision.Notes)
	}
	if len(models.calls) != 0 {
		t.Fatalf("the classifier must not run without a snapshot: %d calls", len(models.calls))
	}

	for name, body := range map[string]string{
		"truncated":  `{`,
		"wrong type": `[]`,
		"no models":  `{"p10":{},"p90":{},"models":{}}`,
		"null":       `null`,
	} {
		path := filepath.Join(t.TempDir(), "lb.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		deps := Deps{Cfg: testRouter(), Models: newScripted(`{"c":"coding","p":1}`), Now: func() time.Time { return fixedNow }}
		deps.Cfg.DataPath = path
		decision = Order(ctx, deps, "plan", "Explain the parser", []string{"zai/glm-5.4"})
		if decision.Ranked != nil || len(decision.Notes) != 1 || !strings.HasPrefix(decision.Notes[0], "router: LiveBench snapshot at "+path+" is unusable: ") || !strings.HasSuffix(decision.Notes[0], "; keeping the configured order") {
			t.Errorf("%s: decision = %+v, want one unusable-snapshot note", name, decision)
		}
	}
	if deps.Cfg.DataPath != "" {
		t.Fatal("Order must not mutate its deps")
	}
}

func TestOrderStaleSnapshotAddsANote(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		fetched time.Time
		days    int
		stale   bool
	}{
		{"fresh", fixedNow.Add(-24 * time.Hour), 0, false},
		{"edge", fixedNow.Add(-45 * 24 * time.Hour), 0, false},
		{"one day over", fixedNow.Add(-46 * 24 * time.Hour), 0, true},
		{"undated", time.Time{}, 0, true},
		{"custom window", fixedNow.Add(-20 * 24 * time.Hour), 10, true},
		{"custom window fresh", fixedNow.Add(-20 * 24 * time.Hour), 30, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := testSnapshot()
			snap.Fetched = tc.fetched
			path := writeSnapshot(t, snap)
			cfg := testRouter()
			cfg.DataPath, cfg.StaleDays = path, tc.days
			deps := Deps{Cfg: cfg, Models: newScripted(`{"c":"coding","p":1}`), Classifier: NewClassifier(), Now: func() time.Time { return fixedNow }}
			decision := Order(ctx, deps, "plan", "Explain the parser", []string{"prov/strong", "prov/cheap"})
			if len(decision.Ranked) != 2 {
				t.Fatalf("ranked = %+v", decision)
			}
			var stale, summaries []string
			for _, note := range decision.Notes {
				if strings.HasPrefix(note, "router[") {
					summaries = append(summaries, note)
				} else if strings.Contains(note, "snapshot") {
					stale = append(stale, note)
				}
			}
			if len(summaries) != 1 || !strings.HasPrefix(summaries[0], "router[classifier]: prov/strong U=1.00 [standard] | prov/cheap U=0.50 [standard]") {
				t.Fatalf("summaries = %q, want exactly one ranking summary: %q", summaries, decision.Notes)
			}
			if !tc.stale {
				if len(stale) != 0 {
					t.Fatalf("notes = %q, want no staleness note", decision.Notes)
				}
				return
			}
			if len(stale) != 1 {
				t.Fatalf("notes = %q, want exactly one staleness note", decision.Notes)
			}
			want := "router: LiveBench snapshot from " + tc.fetched.Format(dateLayout) + " is older than 45 days"
			if tc.days != 0 {
				want = "router: LiveBench snapshot from " + tc.fetched.Format(dateLayout) + " is older than 10 days"
			}
			if tc.fetched.IsZero() {
				want = "router: LiveBench snapshot has no fetched date; refresh it (stale after 45 days)"
			}
			if stale[0] != want {
				t.Fatalf("staleness note = %q, want %q", stale[0], want)
			}
		})
	}
}

func TestOrderRanksCandidatesWithCostsAndQuota(t *testing.T) {
	ctx := context.Background()
	snap := testSnapshot()
	snap.Fetched = fixedNow
	path := writeSnapshot(t, snap)
	cfg := testRouter()
	cfg.DataPath = path
	cfg.Aliases = map[string]string{"antigravity/gemini-4-carbon-medium": "strong", "zai/glm-5.4": "strong", "ollama-cloud/kimi-k2.7-code": "cheap"}

	models := newScripted(`{"c":"coding","p":1}`)
	var infoCalls []string
	models.InfoFn = func(provider, id string) (ports.ModelInfo, bool) {
		infoCalls = append(infoCalls, provider+"/"+id)
		if provider != "zai" {
			return ports.ModelInfo{}, false
		}
		return ports.ModelInfo{CostIn: 10, CostOut: 40, CacheRead: 1, ContextWindow: 200000, MaxTokens: 98304}, true
	}
	var quotaCalls []string
	deps := Deps{
		Cfg:        cfg,
		Models:     models,
		Now:        func() time.Time { return fixedNow },
		Classifier: NewClassifier(),
		Quota: func(_ context.Context, key string) (float64, bool) {
			quotaCalls = append(quotaCalls, key)
			switch key {
			case "antigravity/gemini-4-carbon-medium":
				return 0.9, true
			case "ollama-cloud/kimi-k2.7-code":
				return 0.1, true
			}
			return 0, false
		},
	}
	prompt := "Explain the parser"
	decision := Order(ctx, deps, "plan", prompt, []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash", "zai/glm-5.4", ""})

	if decision.Source != SourceClassifier || len(models.calls) != 1 {
		t.Fatalf("source = %q after %d calls, want classifier after 1", decision.Source, len(models.calls))
	}
	assertDist(t, decision.Dist, map[string]float64{"coding": 0.7, "reasoning": 0.18, "language": 0.12})
	if got := keys(decision.Ranked); !slices.Equal(got, []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"}) {
		t.Fatalf("ranked = %v (%+v)", got, decision.Ranked)
	}
	reference := (0.0105 + 0.0185) / 2
	zaiCost := (float64(len(prompt)/4)*10 + 1500*40) / 1e6 * 1.05
	want := []Scored{
		{"antigravity/gemini-4-carbon-medium", 1, 0.0185, 1 - 0.15*math.Log10(0.0185/reference), true, modelconfig.TierFrontier},
		{"zai/glm-5.4", 1, zaiCost, 1 - 0.15*math.Log10(zaiCost/reference), true, modelconfig.TierStandard},
		{"ollama-cloud/kimi-k2.7-code", 0.5, 0.0025, 0.5 - 0.15*math.Log10(0.0025/reference), true, modelconfig.TierStandard},
		{"opencode-go/deepseek-v4.1-flash", 0.45, 0.0105, 0.45 - 0.15*math.Log10(0.0105/reference), false, modelconfig.TierLight},
	}
	for i, w := range want {
		got := decision.Ranked[i]
		if got.Key != w.Key || !near(got.Q, w.Q) || !near(got.C, w.C) || !near(got.U, w.U) || got.Known != w.Known {
			t.Errorf("ranked[%d] = %+v, want %+v", i, got, w)
		}
	}
	if want := "router[classifier]: antigravity/gemini-4-carbon-medium U=0.98 [frontier] | zai/glm-5.4 U=0.90 [standard] | ollama-cloud/kimi-k2.7-code U=0.61 [standard]"; decision.Notes[0] != want {
		t.Errorf("summary = %q, want %q", decision.Notes[0], want)
	}
	if want := "router: Pareto-dominated: zai/glm-5.4, opencode-go/deepseek-v4.1-flash"; decision.Notes[1] != want {
		t.Errorf("dominated note = %q, want %q", decision.Notes[1], want)
	}
	if len(decision.Notes) != 3 || decision.Notes[2] != "router: unscored (not in LiveBench; tried last): opencode-go/deepseek-v4.1-flash" {
		t.Errorf("notes = %q", decision.Notes)
	}
	if !slices.Equal(quotaCalls, []string{"antigravity/gemini-4-carbon-medium", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"}) {
		t.Errorf("quota calls = %q, want only quota providers and no duplicates", quotaCalls)
	}
	if !slices.Equal(infoCalls, []string{"zai/glm-5.3-flash", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"}) {
		t.Errorf("info calls = %q, want the decider lookup for the max-token clamp then one per candidate", infoCalls)
	}
	if req := models.calls[0]; req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) || !strings.HasPrefix(req.Messages[0].Content, "stage: plan\n\n") {
		t.Errorf("classifier request = %+v", req)
	}

	models.InfoFn = func(provider, id string) (ports.ModelInfo, bool) {
		if provider != "zai" {
			return ports.ModelInfo{}, false
		}
		return ports.ModelInfo{CostIn: 10, CostOut: 40, ContextWindow: 1000}, true
	}
	narrow := Order(ctx, deps, "plan", prompt, []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"})
	if got := keys(narrow.Ranked); !slices.Equal(got, []string{"ollama-cloud/kimi-k2.7-code"}) {
		t.Errorf("a model whose context window cannot hold the estimate must be dropped: %v", got)
	}

	execute := Order(ctx, deps, "execute", prompt, []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.7-code"})
	if execute.Source != SourcePrior || len(models.calls) != 1 {
		t.Errorf("execute must use its prior: %q after %d calls", execute.Source, len(models.calls))
	}
	if !strings.HasPrefix(execute.Notes[0], "router[prior]: ") {
		t.Errorf("notes = %q", execute.Notes)
	}

	missing := newScripted(`{"c":"coding","p":1}`)
	missing.findOK = false
	deps.Models = missing
	deps.Classifier = NewClassifier()
	fallback := Order(ctx, deps, "plan", prompt, []string{"zai/glm-5.4"})
	if fallback.Source != SourceFallback || len(missing.calls) != 0 {
		t.Errorf("a decider the registry does not know must fall back without a call: %q after %d calls", fallback.Source, len(missing.calls))
	}
	assertDist(t, fallback.Dist, Prior(cfg, "plan"))

	deps.Models = nil
	if none := Order(ctx, deps, "plan", prompt, []string{"prov/strong", "prov/strong"}); none.Source != SourceFallback || len(none.Ranked) != 1 || none.Ranked[0].C != 1 || none.Ranked[0].U != 1 {
		t.Errorf("without models the registry prices are unknown and duplicates collapse: %+v", none)
	}
	if empty := Order(ctx, deps, "plan", "", nil); len(empty.Ranked) != 0 || empty.Notes[len(empty.Notes)-1] != "router[fallback]: no candidates" {
		t.Errorf("no keys must still summarize: %+v", empty)
	}
}

func TestOrderUsesTheDefaultPathAndClassifier(t *testing.T) {
	freshDefaultClassifier(t)
	ctx := context.Background()
	dir := t.TempDir()
	snap := testSnapshot()
	snap.Fetched = fixedNow
	writeSnapshotFile(t, SnapshotPath(dir), snap)
	deps := Deps{Cfg: testRouter(), Models: newScripted(`{"c":"coding","p":1}`), AgentDir: dir, Now: func() time.Time { return fixedNow }}
	decision := Order(ctx, deps, "research", "Map the architecture", []string{"prov/strong", "prov/cheap"})
	if decision.Source != SourceClassifier || len(decision.Ranked) != 2 || decision.Notes[0] != "router[classifier]: prov/strong U=1.00 [standard] | prov/cheap U=0.50 [standard]" {
		t.Fatalf("decision = %+v", decision)
	}
	if _, cached := defaultClassifier.lookup(cacheKey(deps.Cfg, "research", "Map the architecture")); !cached {
		t.Fatal("Order must use the shared classifier when none is given")
	}
	if SnapshotPath("agent") != filepath.Join("agent", SnapshotName) {
		t.Fatal("SnapshotPath mismatch")
	}
}

func TestOrderCachesTheSnapshotByMtime(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lb.json")
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	cfg := testRouter()
	cfg.DataPath = path
	deps := func() Deps {
		return Deps{Cfg: cfg, Models: newScripted(`{"c":"coding","p":1}`), Classifier: NewClassifier(), Now: func() time.Time { return fixedNow }}
	}
	keysOnly := []string{"prov/strong", "prov/cheap"}
	setTimes := func(at time.Time) {
		t.Helper()
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write := func(snap Snapshot) {
		t.Helper()
		snap.Fetched = fixedNow
		writeSnapshotFile(t, path, snap)
	}

	write(testSnapshot())
	setTimes(base)
	if got := keys(Order(ctx, deps(), "plan", "a", keysOnly).Ranked); !slices.Equal(got, []string{"prov/strong", "prov/cheap"}) {
		t.Fatalf("first load = %v", got)
	}

	second := testSnapshot()
	second.Models["strong"], second.Models["cheap"] = uniform(65), uniform(80)
	write(second)
	later := base.Add(2 * time.Second)
	setTimes(later)
	if got := keys(Order(ctx, deps(), "plan", "b", keysOnly).Ranked); !slices.Equal(got, []string{"prov/cheap", "prov/strong"}) {
		t.Fatalf("a new mtime must reload the snapshot: %v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(strings.Repeat("!", int(info.Size()))), 0o600); err != nil {
		t.Fatal(err)
	}
	setTimes(later)
	if got := keys(Order(ctx, deps(), "plan", "c", keysOnly).Ranked); !slices.Equal(got, []string{"prov/cheap", "prov/strong"}) {
		t.Fatalf("an unchanged mtime and size must serve the cached snapshot: %v", got)
	}
	setTimes(base)
	if cached := Order(ctx, deps(), "plan", "d", keysOnly); cached.Ranked != nil || len(cached.Notes) != 1 || !strings.Contains(cached.Notes[0], "unusable") {
		t.Fatalf("a changed mtime must re-read the file: %+v", cached)
	}
}
