package access_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
)

const (
	first = iota
	second
	third
)

func TestATableSaysWhatEachStageMayUse(t *testing.T) {
	refuseBig := func(_ context.Context, limit int, call access.Call) (string, map[string]any) {
		if n, _ := call.Input["n"].(int); n > limit {
			return "too big", nil
		}
		return "", map[string]any{"n": 1}
	}
	table := access.Must(access.Rule[int]{In: access.In(third)},
		access.Rule[int]{Tools: []string{"read", "look"}, In: access.Every},
		access.Rule[int]{Tools: []string{"count"}, In: access.In(second), Check: refuseBig, Elsewhere: "count in the second stage"},
	)
	if got := table.Offers(first); !slices.Equal(got, []string{"read", "look"}) {
		t.Errorf("first offers %v", got)
	}
	if got := table.Offers(second); !slices.Equal(got, []string{"read", "look", "count"}) {
		t.Errorf("second offers %v", got)
	}
	decide := func(stage int, tool string, n int) access.Decision {
		return table.Decide(t.Context(), 5, access.Call{Stage: stage, Tool: tool, Input: map[string]any{"n": n}})
	}
	if d := decide(first, "count", 1); d.OK() || d.Refused != "count in the second stage" {
		t.Errorf("count in the first stage: %+v", d)
	}
	if d := decide(second, "count", 9); d.OK() || d.Refused != "too big" {
		t.Errorf("a check: %+v", d)
	}
	if d := decide(second, "count", 1); !d.OK() || d.Input["n"] != 1 {
		t.Errorf("a rewrite: %+v", d)
	}
	if decide(first, "shell", 0).OK() || !decide(third, "shell", 0).OK() {
		t.Error("a tool the table does not name is not where otherwise says")
	}
	if _, err := access.New(access.Rule[int]{}, access.Rule[int]{Tools: []string{"read"}}, access.Rule[int]{Tools: []string{"read"}}); err == nil {
		t.Error("a tool has two rules")
	}
}
