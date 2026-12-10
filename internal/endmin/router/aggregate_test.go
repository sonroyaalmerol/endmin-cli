package router

import (
	"errors"
	"math"
	"strings"
	"testing"
)

const categoriesJSON = `{
  "Reasoning": ["typos", "spatial", "zebra_puzzle", "web_of_lies_v2"],
  "Coding": ["code_generation", "code_completion"],
  "Agentic Coding": ["javascript", "python"],
  "Mathematics": ["AMPS_Hard", "math_comp"],
  "Data Analysis": ["tablejoin", "tablereformat"],
  "Language": ["connections", "typos"],
  "IF": ["paraphrase", "summarize"]
}`

const tasksCSV = `model,AMPS_Hard,code_completion,code_generation,connections,javascript,math_comp,paraphrase,python,spatial,summarize,tablejoin,tablereformat,typos,zebra_puzzle
alpha,80,70,90,60,50,84,66,54,72,78,40,44,58,62
beta,60,65,,80,,70,,,,,50,52,70,
gamma,-,abc,,,,1e3,,,,,,,,,,
`

func TestParseCategoriesReadsTheLiveBenchGroups(t *testing.T) {
	groups, err := ParseCategories(strings.NewReader(categoriesJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 7 || strings.Join(groups["Reasoning"], ",") != "typos,spatial,zebra_puzzle,web_of_lies_v2" || len(groups["IF"]) != 2 {
		t.Fatalf("groups = %v", groups)
	}
	for name, body := range map[string]string{"empty": `{}`, "null": `null`, "array": `[]`, "invalid": `{`, "wrong type": `{"Coding": "x"}`} {
		if _, err := ParseCategories(strings.NewReader(body)); err == nil {
			t.Errorf("%s: want an error", name)
		} else if (body == `{}` || body == `null`) && !errors.Is(err, ErrNoCategories) {
			t.Errorf("%s: err = %v, want ErrNoCategories", name, err)
		}
	}
	site, err := ParseCategories(strings.NewReader(`{"Long Agentic":["long_agentic"],"_overall_weights":{"Long Agentic":2.0}}`))
	if err != nil || len(site) != 1 || site["Long Agentic"][0] != "long_agentic" {
		t.Fatalf("underscore keys must be skipped: %v %v", site, err)
	}
	if _, err := ParseCategories(strings.NewReader(`{"_overall_weights":{}}`)); !errors.Is(err, ErrNoCategories) {
		t.Fatalf("only metadata keys: err = %v, want ErrNoCategories", err)
	}
}

func TestSiteDiscoveryHelpers(t *testing.T) {
	script, err := SiteScript([]byte(`<head><script defer="defer" src="./static/js/main.c4466d1c.js"></script></head>`))
	if err != nil || script != "./static/js/main.c4466d1c.js" {
		t.Fatalf("SiteScript = %q, %v", script, err)
	}
	if _, err := SiteScript([]byte(`<html></html>`)); !errors.Is(err, ErrNoSiteScript) {
		t.Fatalf("no script: err = %v", err)
	}
	releases, version, err := SiteReleases([]byte(`r="?v=1796428554";Yt=["20261014","20261025","20261106"],en=["2024-06-24","2025-04-02"],z=["20261025"]`))
	if err != nil || strings.Join(releases, ",") != "20261106,20261025,20261014" || version != "1796428554" {
		t.Fatalf("SiteReleases = %v %q %v", releases, version, err)
	}
	if _, _, err := SiteReleases([]byte(`en=["2024-06-24"]`)); !errors.Is(err, ErrNoReleases) {
		t.Fatalf("no releases: err = %v", err)
	}
	if ReleaseDate("20261106") != "2026-11-06" || ReleaseDate("x") != "x" {
		t.Fatal("ReleaseDate mismatch")
	}
}

func TestAggregateAveragesTasksIntoCategories(t *testing.T) {
	models, err := ParseCSV(strings.NewReader(tasksCSV))
	if err != nil {
		t.Fatal(err)
	}
	groups, err := ParseCategories(strings.NewReader(categoriesJSON))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Aggregate(models, groups)
	if err != nil {
		t.Fatal(err)
	}
	alpha := map[string]float64{
		"reasoning":             (58 + 72 + 62) / 3,
		"coding":                (70 + 90) / 2,
		"agentic_coding":        (50 + 54) / 2,
		"mathematics":           (80 + 84) / 2,
		"data_analysis":         (40 + 44) / 2,
		"language":              (60 + 58) / 2,
		"instruction_following": (66 + 78) / 2,
	}
	if len(got) != 3 || len(got["alpha"]) != len(alpha) {
		t.Fatalf("aggregated = %v", got)
	}
	for key, want := range alpha {
		if !near(got["alpha"][key], want) {
			t.Errorf("alpha[%s] = %v, want %v", key, got["alpha"][key], want)
		}
	}
	for _, task := range []string{"typos", "amphs_hard", "amps_hard", "web_of_lies_v2"} {
		if _, ok := got["alpha"][task]; ok {
			t.Errorf("task columns and missing tasks must not leak into the snapshot: %v", got["alpha"])
		}
	}
	if !near(got["beta"]["coding"], 65) || !near(got["beta"]["mathematics"], 65) || !near(got["beta"]["reasoning"], 70) || !near(got["beta"]["language"], 75) {
		t.Errorf("beta = %v, want averages over the numeric cells only", got["beta"])
	}
	if _, ok := got["beta"]["agentic_coding"]; ok {
		t.Errorf("beta has no agentic scores: %v", got["beta"])
	}
	if !near(got["gamma"]["mathematics"], 1000) || len(got["gamma"]) != 1 {
		t.Errorf("gamma = %v, want only mathematics from the 1e3 cell", got["gamma"])
	}

	perCategory := map[string]map[string]float64{"alpha": {"instruction_following": 1, "math": 2, "data_analysis": 3}}
	kept, err := Aggregate(perCategory, map[string][]string{"IF": {"instruction_following"}, "Mathematics": {"math"}, "Data Analysis": {"data_analysis"}})
	if err != nil {
		t.Fatal(err)
	}
	if !near(kept["alpha"]["instruction_following"], 1) || !near(kept["alpha"]["mathematics"], 2) || !near(kept["alpha"]["data_analysis"], 3) || len(kept["alpha"]) != 3 {
		t.Fatalf("aliases = %v", kept["alpha"])
	}
	if _, err := Aggregate(models, map[string][]string{"Coding": {"nope"}}); !errors.Is(err, ErrNoOverlap) {
		t.Fatalf("no overlap err = %v", err)
	}
	if _, err := Aggregate(map[string]map[string]float64{}, groups); !errors.Is(err, ErrNoOverlap) {
		t.Fatalf("no models err = %v", err)
	}
	nan, err := Aggregate(map[string]map[string]float64{"alpha": {"typos": math.NaN(), "spatial": 50}}, groups)
	if err != nil || !near(nan["alpha"]["reasoning"], 50) || len(nan["alpha"]) != 1 {
		t.Fatalf("NaN cells = %v %v", nan, err)
	}
	if CategoryKey("IF") != "instruction_following" || CategoryKey(" Agentic Coding ") != "agentic_coding" || CategoryKey("Math") != "mathematics" || CategoryKey("Reasoning") != "reasoning" {
		t.Fatal("CategoryKey mismatch")
	}
}

func TestImportedSnapshotRanksModels(t *testing.T) {
	models, err := ParseCSV(strings.NewReader(tasksCSV))
	if err != nil {
		t.Fatal(err)
	}
	groups, err := ParseCategories(strings.NewReader(categoriesJSON))
	if err != nil {
		t.Fatal(err)
	}
	aggregated, err := Aggregate(models, groups)
	if err != nil {
		t.Fatal(err)
	}
	p10, p90 := Percentiles(aggregated)
	snap := Snapshot{Models: aggregated, P10: p10, P90: p90}
	cfg := testRouter()
	cfg.Categories = map[string]map[string]float64{"coding": {"coding": 0.8, "agentic_coding": 0.2}}
	cfg.Aliases = map[string]string{"prov/alpha": "alpha", "prov/beta": "beta"}
	ranked := Rank(cfg, snap, "review", map[string]float64{"coding": 1}, []Candidate{{Key: "prov/beta"}, {Key: "prov/alpha"}}, Estimate{})
	if got := keys(ranked); len(got) != 1 || got[0] != "prov/alpha" || ranked[0].Q != 1 {
		t.Fatalf("an aggregated snapshot must rank through the default categories and drop beta below the floor: %+v", ranked)
	}
	if second := Rank(cfg, snap, "review", map[string]float64{"coding": 1}, []Candidate{{Key: "prov/beta"}}, Estimate{}); len(second) != 1 || !near(second[0].Q, 7.0/48) {
		t.Fatalf("beta alone stays under the floor but is kept as the only candidate: %+v", second)
	}
}
