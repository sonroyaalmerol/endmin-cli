package memory

import "testing"

func TestEachPartOfTheNeedRaisesTheScore(t *testing.T) {
	applies := Provenance{Applicability: []string{"execute"}, Sources: []string{"internal/store.go"}}
	for name, need := range map[string]Need{
		"task":   {Task: "retries"},
		"stage":  {Stage: "Execute"},
		"symbol": {Symbols: []string{"SetRule"}},
		"path":   {Paths: []string{"internal/store.go"}},
	} {
		if score := need.Score("SetRule retries", nil, applies); score <= 0 {
			t.Errorf("%s: score = %d, want a match to count", name, score)
		}
	}
}

func TestAnUnrelatedNeedScoresNothing(t *testing.T) {
	need := Need{Task: "deploy", Stage: "design", Symbols: []string{"Open", ""}, Paths: []string{"docs/a.md"}}
	if score := need.Score("retries", []string{"**/*.go"}, Provenance{}); score != 0 {
		t.Fatalf("score = %d, want 0 when nothing matches", score)
	}
}
