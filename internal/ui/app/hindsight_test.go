package app

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

func newHindsightHands(t *testing.T) (*hands, string) {
	t.Helper()
	agentDir, cwd := t.TempDir(), t.TempDir()
	h := newHands(t, func(o *Options, _ *fakeBackend, _ *fakeConfig) {
		o.AgentDir = agentDir
		o.Cwd = cwd
	})
	return h, agentDir
}

func hindsightPath(t *testing.T, agentDir, cwd string) string {
	t.Helper()
	repo, err := memory.ResolveRepoID(t.Context(), cwd)
	if err != nil {
		t.Fatalf("resolve repo: %v", err)
	}
	return hindsight.Path(agentDir, repo.ID)
}

func seedHindsight(t *testing.T, h *hands, agentDir string) string {
	t.Helper()
	path := hindsightPath(t, agentDir, h.opts.Cwd)
	store, err := hindsight.Load(path)
	if err != nil {
		t.Fatalf("load hindsight store: %v", err)
	}
	rule := store.Upsert(hindsight.Rule{
		Tool:       "bash",
		ArgPattern: hindsight.ArgPattern("go test ./a/..."),
		Signature:  "x",
		Hint:       "use -count=1",
	})
	if err := store.Set(rule.ID, true, ""); err != nil {
		t.Fatalf("enable rule: %v", err)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("save rule: %v", err)
	}
	return rule.ID
}

func TestHindsightOffDisablesRuleOnDisk(t *testing.T) {
	h, agentDir := newHindsightHands(t)
	id := seedHindsight(t, h, agentDir)
	h.write("/hindsight off " + id)
	h.sees("hindsight rule " + id + " disabled")
	store, err := hindsight.Load(hindsightPath(t, agentDir, h.opts.Cwd))
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	rules := store.Rules()
	if len(rules) != 1 || rules[0].ID != id || rules[0].Enabled {
		t.Fatalf("rules after off = %+v, want %s disabled", rules, id)
	}
}

func TestHindsightListShowsRule(t *testing.T) {
	h, agentDir := newHindsightHands(t)
	id := seedHindsight(t, h, agentDir)
	h.write("/hindsight")
	h.sees("Hindsight rules", id, "bash", "use -count=1")
}

func TestHindsightListWithoutRulesNoticesEmpty(t *testing.T) {
	h, _ := newHindsightHands(t)
	h.write("/hindsight list")
	h.sees("no hindsight rules yet")
}

func TestHindsightBadUsageWarns(t *testing.T) {
	h, _ := newHindsightHands(t)
	h.write("/hindsight bogus")
	h.sees("usage: /hindsight")
}

func TestHindsightUnknownVerbWarnsUsage(t *testing.T) {
	h, _ := newHindsightHands(t)
	h.write("/hindsight bogus id")
	h.sees("usage: /hindsight")
}

func TestHindsightRemoveUnknownRuleWarnsNoRule(t *testing.T) {
	h, _ := newHindsightHands(t)
	h.write("/hindsight rm nope")
	h.sees("hindsight: no rule", "nope")
}

func TestHindsightWithoutAgentDirWarnsUnavailable(t *testing.T) {
	h := newHands(t, nil)
	h.write("/hindsight")
	h.sees("hindsight rules are unavailable in this session")
}
