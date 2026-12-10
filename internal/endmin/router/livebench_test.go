package router

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const leaderboardCSV = `Model,Overall,Reasoning,Coding,Agentic Coding,Mathematics,Data Analysis,Language,Instruction-Following
alpha,77.2,80.1,82.5,71.0,76.4,70.2,78.9,81.3
beta,70.0,72.5,74.0,,68.1,66.0,71.2,69.9
gamma,70.0,-,65%,abc,1e3,66.5,NaN,Inf
,1,2,3,4,5,6,7,8

alpha,,,,,,,,
delta,55,50,52,51,53,49,54,56
`

func TestParseCSVNormalizesHeadersAndSkipsNonNumericCells(t *testing.T) {
	models, err := ParseCSV(strings.NewReader(leaderboardCSV))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 4 {
		t.Fatalf("models = %v, want alpha beta gamma delta", models)
	}
	wantAlpha := map[string]float64{"overall": 77.2, "reasoning": 80.1, "coding": 82.5, "agentic_coding": 71.0, "mathematics": 76.4, "data_analysis": 70.2, "language": 78.9, "instruction_following": 81.3}
	if len(models["alpha"]) != len(wantAlpha) {
		t.Fatalf("alpha = %v, want %v", models["alpha"], wantAlpha)
	}
	for name, value := range wantAlpha {
		if !near(models["alpha"][name], value) {
			t.Errorf("alpha[%s] = %v, want %v", name, models["alpha"][name], value)
		}
	}
	if _, ok := models["beta"]["agentic_coding"]; ok || len(models["beta"]) != 7 {
		t.Errorf("beta = %v, want the empty cell skipped", models["beta"])
	}
	if got := models["gamma"]; len(got) != 3 || !near(got["overall"], 70) || !near(got["mathematics"], 1000) || !near(got["data_analysis"], 66.5) {
		t.Errorf("gamma = %v, want only the numeric cells (-, %%, abc, NaN and Inf skipped)", got)
	}
	if got := models["delta"]; len(got) != 8 || !near(got["instruction_following"], 56) {
		t.Errorf("delta = %v", got)
	}
}

func TestParseCSVErrors(t *testing.T) {
	if _, err := ParseCSV(strings.NewReader("")); !errors.Is(err, ErrNoHeader) {
		t.Fatalf("empty csv err = %v, want ErrNoHeader", err)
	}
	if _, err := ParseCSV(strings.NewReader("Model,Overall\n")); !errors.Is(err, ErrNoScores) {
		t.Fatalf("header-only csv err = %v, want ErrNoScores", err)
	}
	if _, err := ParseCSV(strings.NewReader("Model,Overall\nalpha,1\n")); err != nil {
		t.Fatalf("one score is enough: %v", err)
	}
	if _, err := ParseCSV(strings.NewReader("Model,Overall\nalpha,1\n\"unterminated,2\n")); err == nil || errors.Is(err, ErrNoScores) {
		t.Fatalf("malformed csv err = %v, want the csv error", err)
	}
	if got := NormalizeHeader("  Instruction-Following "); got != "instruction_following" {
		t.Fatalf("NormalizeHeader = %q", got)
	}
	if got := NormalizeHeader("Agentic  Coding"); got != "agentic__coding" {
		t.Fatalf("NormalizeHeader = %q", got)
	}
}

func TestPercentiles(t *testing.T) {
	p10, p90 := Percentiles(map[string]map[string]float64{
		"a": {"coding": 10, "reasoning": 50},
		"b": {"coding": 20, "reasoning": 50},
		"c": {"coding": 30},
		"d": {"coding": 40, "reasoning": math.NaN()},
	})
	if !near(p10["coding"], 13) || !near(p90["coding"], 37) {
		t.Fatalf("coding percentiles = %v / %v, want 13 and 37 (linear interpolation)", p10["coding"], p90["coding"])
	}
	if !near(p10["reasoning"], 50) || !near(p90["reasoning"], 50) {
		t.Fatalf("reasoning percentiles = %v / %v, want 50 and 50 (NaN skipped)", p10["reasoning"], p90["reasoning"])
	}
	single10, single90 := Percentiles(map[string]map[string]float64{"only": {"coding": 42}})
	if !near(single10["coding"], 42) || !near(single90["coding"], 42) {
		t.Fatalf("a single value is both percentiles: %v %v", single10, single90)
	}
	empty10, empty90 := Percentiles(map[string]map[string]float64{})
	if len(empty10) != 0 || len(empty90) != 0 {
		t.Fatalf("empty percentiles = %v %v", empty10, empty90)
	}
	if !math.IsNaN(percentile(nil, 10)) || !near(percentile([]float64{1, 2}, 50), 1.5) {
		t.Fatal("percentile edge cases")
	}
}

func TestWriteSnapshotIsAtomicAndReloadable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "dir")
	path := filepath.Join(dir, SnapshotName)
	snap := Snapshot{
		Release: "2025-06-01",
		Fetched: fixedNow,
		P10:     map[string]float64{"coding": 50},
		P90:     map[string]float64{"coding": 90},
		Models:  map[string]map[string]float64{"strong": uniform(90)},
		Prices:  map[string]Price{"prov/x": {In: 1, Out: 2}},
	}
	if err := WriteSnapshot(path, snap); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != SnapshotName {
		t.Fatalf("dir = %v (%v), want only the snapshot and no temp files", entries, err)
	}
	loaded, err := LoadSnapshot(path)
	if err != nil {
		t.Fatalf("LoadSnapshot: %v", err)
	}
	if loaded.Release != "2025-06-01" || !loaded.Fetched.Equal(fixedNow) || !near(loaded.P10["coding"], 50) || !near(loaded.Models["strong"]["coding"], 90) || loaded.Prices["prov/x"] != (Price{In: 1, Out: 2}) {
		t.Fatalf("loaded = %+v", loaded)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"release":"2025-06-01"`, `"fetched":"2025-06-01T12:00:00Z"`, `"p10":{"coding":50}`, `"prices":{"prov/x":{"in":1,"out":2}}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("json lacks %s: %s", want, raw)
		}
	}

	if _, err := LoadSnapshot(filepath.Join(t.TempDir(), "none.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing snapshot err = %v, want not-exist", err)
	}
	empty := filepath.Join(t.TempDir(), SnapshotName)
	if err := WriteSnapshot(empty, Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(empty); !errors.Is(err, ErrNoModels) {
		t.Fatalf("a snapshot without models is written but unusable: %v", err)
	}
}

func TestSnapshotStale(t *testing.T) {
	snap := Snapshot{Fetched: fixedNow}
	if snap.Stale(fixedNow.Add(45*24*time.Hour), 45) || snap.Stale(fixedNow.Add(-24*time.Hour), 45) {
		t.Fatal("45 days exactly and a future date are not stale")
	}
	if !snap.Stale(fixedNow.Add(45*24*time.Hour+time.Second), 45) {
		t.Fatal("one second over the window is stale")
	}
	if !(Snapshot{}).Stale(fixedNow, 45) || (Snapshot{}).Stale(fixedNow, 0) {
		t.Fatal("an undated snapshot is stale unless the window is disabled")
	}
}
