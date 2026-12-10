package router

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestEscalatorTierCeiling(t *testing.T) {
	for _, ceiling := range []string{"light", "standard", "frontier", ""} {
		t.Run(ceiling, func(t *testing.T) {
			cfg := testRouter()
			cfg.MaxTier = nil
			if ceiling != "" {
				cfg.MaxTier = map[string]string{"execute": ceiling, "review": "standard"}
			}
			esc := NewEscalator()
			out, _, attempts := esc.Prepare(cfg, "task", "execute", nil)
			if attempts != 0 || out.MaxTierFor("execute") != cfg.MaxTierFor("execute") || (out.MaxTier == nil) != (cfg.MaxTier == nil) {
				t.Fatal("fresh config changed")
			}
			for i, model := range []string{"a", "b", "c"} {
				esc.Record("task", model)
				out, _, _ = esc.Prepare(cfg, "task", "execute", nil)
				want := min(modelconfig.TierFrontier, cfg.MaxTierFor("execute")+modelconfig.Tier(i+1))
				if out.MaxTierFor("execute") != want {
					t.Fatalf("ceiling = %v, want %v", out.MaxTier, want)
				}
				out.MaxTier["execute"] = "light"
				if cfg.MaxTier["execute"] != ceiling {
					t.Fatal("input tier map mutated")
				}
				if ceiling != "" && out.MaxTier["review"] != "standard" {
					t.Fatal("other stage lost")
				}
			}
		})
	}
}

func TestEscalatorRaisesTheFloorAndExcludesPriorModels(t *testing.T) {
	esc := NewEscalator()
	cfg := testRouter()
	keys := []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"}
	key := TaskKey("run-1", "execute", "Fix the parser")

	out, exclude, attempts := esc.Prepare(cfg, key, "execute", keys)
	if attempts != 0 || exclude != nil || out.FloorFor("execute") != 0.5 || out.Floor["execute"] != 0.5 {
		t.Fatalf("first prepare = floor %v exclude %v attempts %d", out.Floor, exclude, attempts)
	}

	esc.Record(key, "ollama-cloud/kimi-k2.7-code")
	out, exclude, attempts = esc.Prepare(cfg, key, "execute", keys)
	if attempts != 1 || len(exclude) != 1 || !exclude["ollama-cloud/kimi-k2.7-code"] {
		t.Fatalf("second prepare exclude = %v attempts %d", exclude, attempts)
	}
	if !near(out.Floor["execute"], 0.65) || !near(out.FloorFor("execute"), 0.65) || out.Floor["default"] != 0.35 || cfg.Floor["execute"] != 0.5 {
		t.Fatalf("second prepare floor = %+v (config floor %v)", out.Floor, cfg.Floor)
	}
	out.Floor["execute"] = 0
	if cfg.Floor["execute"] != 0.5 {
		t.Fatal("Prepare must clone the floor map")
	}

	esc.Record(key, "zai/glm-5.4")
	esc.Record(key, "zai/glm-5.4")
	out, exclude, attempts = esc.Prepare(cfg, key, "execute", keys)
	if attempts != 2 || !exclude["zai/glm-5.4"] || len(exclude) != 2 || !near(out.Floor["execute"], 0.8) {
		t.Fatalf("third prepare = floor %v exclude %v attempts %d (recording the same model twice must not count twice)", out.Floor, exclude, attempts)
	}

	esc.Record(key, "antigravity/gemini-4-carbon-medium")
	out, _, attempts = esc.Prepare(cfg, key, "execute", keys)
	if attempts != 3 || !near(out.Floor["execute"], 0.9) {
		t.Fatalf("the floor must cap at 0.9: %v (attempts %d)", out.Floor, attempts)
	}

	esc.Record(key, "opencode-go/deepseek-v4.1-flash")
	short := keys[:3]
	out, exclude, _ = esc.Prepare(cfg, key, "execute", short)
	if !near(out.Floor["execute"], 0.9) || len(exclude) != 3 || exclude["opencode-go/deepseek-v4.1-flash"] {
		t.Fatalf("exclude must only name keys of the current candidate list: %v floor %v", exclude, out.Floor)
	}

	other := TaskKey("run-1", "review", "Fix the parser")
	out, exclude, attempts = esc.Prepare(cfg, other, "review", keys)
	if attempts != 0 || exclude != nil || out.FloorFor("review") != 0.35 || out.Floor["review"] != 0 {
		t.Fatalf("a different stage is a fresh task: %+v %v %d", out.Floor, exclude, attempts)
	}
	out, exclude, attempts = esc.Prepare(cfg, TaskKey("run-2", "execute", "Fix the parser"), "execute", keys)
	if attempts != 0 || exclude != nil || out.FloorFor("execute") != 0.5 {
		t.Fatalf("a different run is a fresh task: %v %d", exclude, attempts)
	}
	out, exclude, attempts = esc.Prepare(cfg, TaskKey("run-1", "execute", "Fix the parser differently"), "execute", keys)
	if attempts != 0 || exclude != nil {
		t.Fatalf("a different prompt is a fresh task: %v %d", exclude, attempts)
	}
	out, _, attempts = esc.Prepare(cfg, key, "plan", keys)
	if attempts != 4 || !near(out.Floor["plan"], 0.9) || out.Floor["execute"] != 0.5 {
		t.Fatalf("the stage only picks which floor is raised: %+v %d", out.Floor, attempts)
	}
}

func TestEscalatorFloorRespectsCustomStepAndFloor(t *testing.T) {
	esc := NewEscalator()
	cfg := testRouter()
	cfg.RetryFloorStep = new(0.05)
	cfg.Floor = map[string]float64{"execute": 0.8, "discover": 0.1}
	key := TaskKey("", "execute", "x")
	esc.Record(key, "a/b")
	out, exclude, _ := esc.Prepare(cfg, key, "execute", []string{"a/b", "c/d"})
	if !near(out.Floor["execute"], 0.85) || len(exclude) != 1 || cfg.Floor["execute"] != 0.8 {
		t.Fatalf("custom step = %v %v", out.Floor, exclude)
	}
	esc.Record(TaskKey("", "discover", "x"), "a/b")
	out, _, _ = esc.Prepare(cfg, TaskKey("", "discover", "x"), "discover", nil)
	if !near(out.Floor["discover"], 0.15) || !near(out.FloorFor("discover"), 0.15) {
		t.Fatalf("discover floor = %+v", out.Floor)
	}

	zero := testRouter()
	zero.RetryFloorStep = new(float64(0))
	key = TaskKey("", "review", "y")
	esc.Record(key, "a/b")
	if out, exclude, attempts := esc.Prepare(zero, key, "review", []string{"a/b"}); attempts != 1 || !exclude["a/b"] || !near(out.Floor["review"], 0.35) {
		t.Fatalf("a zero step keeps the floor but still demotes: %+v %v %d", out.Floor, exclude, attempts)
	}

	bare := modelconfig.Router{Decider: "zai/x"}
	esc.Record(key, "c/d")
	out, _, attempts := esc.Prepare(bare, key, "review", nil)
	if attempts != 2 || out.Floor == nil || !near(out.Floor["review"], 0.65) || bare.Floor != nil {
		t.Fatalf("a router without floors must still get a raised floor: %+v %d", out.Floor, attempts)
	}
}

func TestEscalatorNilAndBounded(t *testing.T) {
	var nilEsc *Escalator
	cfg := testRouter()
	keys := []string{"a/b"}
	out, exclude, attempts := nilEsc.Prepare(cfg, TaskKey("r", "s", "p"), "s", keys)
	if attempts != 0 || exclude != nil || out.FloorFor("s") != 0.35 {
		t.Fatalf("nil escalator prepare = %+v %v %d", out, exclude, attempts)
	}
	nilEsc.Record("k", "a/b")

	esc := NewEscalator()
	esc.Record("", "a/b")
	esc.Record("k", "")
	if _, _, attempts := esc.Prepare(cfg, "k", "execute", keys); attempts != 0 {
		t.Fatal("empty keys and models must be ignored")
	}
	base := TaskKey("run", "execute", "same")
	for i := range escalatorEntries {
		esc.Record(TaskKey("run", "execute", "task "+strings.Repeat("x", i)), "a/b")
	}
	if len(esc.order) != escalatorEntries || len(esc.used) != escalatorEntries {
		t.Fatalf("entries = %d / %d, want %d", len(esc.order), len(esc.used), escalatorEntries)
	}
	esc.Record(base, "a/b")
	if len(esc.order) != escalatorEntries || len(esc.used) != escalatorEntries {
		t.Fatalf("entries after the limit = %d / %d, want %d", len(esc.order), len(esc.used), escalatorEntries)
	}
	if _, _, attempts := esc.Prepare(cfg, TaskKey("run", "execute", "task "+strings.Repeat("x", 0)), "execute", keys); attempts != 0 {
		t.Fatal("the oldest entry must have been dropped")
	}
	if _, _, attempts := esc.Prepare(cfg, TaskKey("run", "execute", "task "+strings.Repeat("x", 1)), "execute", keys); attempts != 1 {
		t.Fatal("the second entry must survive")
	}
	if _, _, attempts := esc.Prepare(cfg, base, "execute", keys); attempts != 1 {
		t.Fatal("the newest entry must survive")
	}
	clone := esc.usedModels(base)
	clone[0] = "zzz"
	if got := esc.usedModels(base)[0]; got != "a/b" {
		t.Fatal("usedModels must return a copy")
	}
	if esc.usedModels("missing") != nil {
		t.Fatal("an unknown task has no used models")
	}
}

func TestTaskKeyNormalizesThePrompt(t *testing.T) {
	if TaskKey("r", "execute", "Fix  the\nparser") != TaskKey("r", "execute", " Fix the parser ") {
		t.Fatal("whitespace must not change the task key")
	}
	if TaskKey("r", "execute", "a") == TaskKey("r", "review", "a") || TaskKey("r", "execute", "a") == TaskKey("q", "execute", "a") {
		t.Fatal("run and stage must separate keys")
	}
	base := strings.Repeat("m", cacheKeyBytes)
	if TaskKey("r", "execute", base) != TaskKey("r", "execute", base+"tail") {
		t.Fatal("only the first 2 KiB must matter")
	}
	wide := strings.Repeat("é", 1500)
	if TaskKey("r", "execute", wide) != TaskKey("r", "execute", wide+"z") {
		t.Fatal("cutting at 2 KiB must land on a rune boundary")
	}
	if TaskKey("", "execute", "a") == TaskKey("r", "execute", "a") || len(TaskKey("r", "execute", "a")) != 32 {
		t.Fatal("an empty run id is still part of the key")
	}
	if TaskKey("r", "execute", "a") == cacheKey(testRouter(), "execute", "a") {
		t.Fatal("task keys and classifier cache keys must not collide")
	}
}

func TestApplyOrder(t *testing.T) {
	keys := []string{"a/1", "b/2", "c/3", "d/4"}
	ranked := Decision{Ranked: []Scored{{Key: "d/4"}, {Key: "b/2"}, {Key: "x/9"}}}
	if got := ApplyOrder(keys, ranked, nil); !slices.Equal(got, []string{"d/4", "b/2", "a/1", "c/3"}) {
		t.Fatalf("ranked first, then the rest in order, unknown ranked keys ignored: %v", got)
	}
	if got := ApplyOrder(keys, ranked, map[string]bool{"d/4": true, "zz": true}); !slices.Equal(got, []string{"b/2", "a/1", "c/3", "d/4"}) {
		t.Fatalf("a demoted key goes last even when ranked: %v", got)
	}
	if got := ApplyOrder(keys, Decision{}, map[string]bool{"a/1": true}); !slices.Equal(got, []string{"b/2", "c/3", "d/4", "a/1"}) {
		t.Fatalf("nil ranking only moves demoted keys last: %v", got)
	}
	if got := ApplyOrder(keys, Decision{}, nil); !slices.Equal(got, keys) {
		t.Fatalf("identity: %v", got)
	}
	if got := ApplyOrder(append(slices.Clone(keys), "c/3", "a/1"), ranked, map[string]bool{"c/3": true}); !slices.Equal(got, []string{"d/4", "b/2", "a/1", "c/3"}) {
		t.Fatalf("duplicates collapse: %v", got)
	}
	if got := ApplyOrder(nil, ranked, nil); len(got) != 0 {
		t.Fatalf("no keys = %v", got)
	}
	const kimi, gemini, codex, glm = "opencode-go/kimi-k2.6", "antigravity/gemini-x", "openai-codex/gpt-5.5", "zai/glm-4.7"
	chain := []string{kimi, gemini, codex, glm}
	for _, tc := range []struct {
		name              string
		unknown, excluded []string
		drop              bool
		want              []string
	}{
		{"glm regression", []string{glm}, nil, false, chain},
		{"degraded", nil, nil, false, []string{kimi, gemini, glm, codex}},
		{"demoted unscored", []string{codex, glm}, nil, false, []string{kimi, gemini, glm, codex}},
		{"excluded unscored", []string{glm}, []string{glm}, false, chain[:3]},
		{"drop", []string{glm}, nil, true, chain[:3]},
		{"drop only unscored", []string{glm, codex, kimi, gemini}, nil, true, []string{glm, kimi, gemini, codex}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decision{Ranked: []Scored{{Key: kimi}, {Key: gemini}}, Unscored: tc.unknown, Excluded: tc.excluded, DropUnscored: tc.drop}
			if got := ApplyOrder(chain, d, map[string]bool{codex: true}); !slices.Equal(got, tc.want) {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
	stable := Decision{Ranked: []Scored{{Key: "a/1"}}}
	if got := ApplyOrder(keys, stable, nil); !slices.Equal(got, []string{"a/1", "b/2", "c/3", "d/4"}) {
		t.Fatalf("partial ranking keeps the original order for the rest: %v", got)
	}
	allDemoted := ApplyOrder(keys, Decision{}, map[string]bool{"a/1": true, "b/2": true, "c/3": true, "d/4": true})
	if !slices.Equal(allDemoted, keys) {
		t.Fatalf("demoting everything keeps the configured order: %v", allDemoted)
	}
	if keys[0] != "a/1" || len(keys) != 4 {
		t.Fatal("ApplyOrder must not mutate its input")
	}
}
