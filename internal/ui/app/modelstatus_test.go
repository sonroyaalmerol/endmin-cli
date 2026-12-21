package app

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestTheFootShowsAModelChangeMadeElsewhereAtOnce(t *testing.T) {
	h := newHands(t, func(_ *Options, b *fakeBackend, _ *fakeConfig) {
		b.quota = []core.Quota{
			{Model: "test/one", Group: "test/one", Buckets: []agent.QuotaBucket{{Window: "5h", Remaining: 0.9}}},
			{Model: "test/two", Group: "test/two", Buckets: []agent.QuotaBucket{{Window: "5h", Remaining: 0.4}}},
		}
	})
	h.write("go")
	if foot := h.foot(); !strings.Contains(foot, "(test) one • medium") || !strings.Contains(foot, "Test one: 10%") {
		t.Fatalf("foot = %s", foot)
	}
	// Another frontend pins a model and sets the effort; this one hears
	// nothing of it but what the run says when asked.
	_ = h.run.SetModel(t.Context(), "test/two")
	_ = h.run.SetEffort(t.Context(), "high")
	h.settle(nil)
	foot := h.foot()
	if !strings.Contains(foot, "(test) two • high") {
		t.Fatalf("foot = %s, want the run's model and effort", foot)
	}
	if foot := h.foot(); strings.Contains(foot, "Test one") {
		t.Fatalf("foot = %s, want nothing of the model no longer in use", foot)
	}
	h.happen(eventModelUpdate, modelUpdateData{Model: "test/two"})
	if foot := h.foot(); !strings.Contains(foot, "Test two: 60%") {
		t.Fatalf("foot = %s, want the quota of the model now in use", foot)
	}
}

func TestBeforeARunTheFootFollowsTheSettings(t *testing.T) {
	h := newHands(t, func(_ *Options, b *fakeBackend, cfg *fakeConfig) {
		b.windows = map[string]int64{"test/one": 100_000, "test/two": 1_000_000}
		cfg.chains = []settings.ConfigSlot{{Name: "home", List: []string{"test/one"}}}
	})
	if foot := h.foot(); !strings.Contains(foot, "(test) one") || !strings.Contains(foot, "0%/100k") {
		t.Fatalf("foot = %s", foot)
	}
	if err := h.cfg.SetChain("home", []string{"test/two", "test/one"}); err != nil {
		t.Fatal(err)
	}
	h.settle(nil)
	if foot := h.foot(); !strings.Contains(foot, "(test) two") || !strings.Contains(foot, "0%/1M") {
		t.Fatalf("foot = %s, want the new primary and its window", foot)
	}
	h.do("/model", "")
	h.pick("one")
	if foot := h.foot(); !strings.Contains(foot, "(test) one") || !strings.Contains(foot, "0%/100k") {
		t.Fatalf("foot = %s, want the pinned model and its window", foot)
	}
	h.write("go")
	if starts := h.backend.starts(); len(starts) != 1 || starts[0].Pin != "test/one" {
		t.Fatalf("starts = %+v, want the run to start on the pin", starts)
	}
}

func TestAResetCountsDownByItself(t *testing.T) {
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.Local)
	reset := now.Add(2*time.Hour + 30*time.Minute + 20*time.Second)
	h := newHands(t, func(_ *Options, b *fakeBackend, _ *fakeConfig) {
		b.quota = []core.Quota{{Model: "test/one", Group: "test/plan", Buckets: []agent.QuotaBucket{{Window: "5h", Remaining: 0.5, Reset: reset}}}}
	})
	h.now = func() time.Time { return now }
	h.settle(nil)
	if foot := h.foot(); !strings.Contains(foot, "resets in 2h 30m") {
		t.Fatalf("foot = %s", foot)
	}
	if got := h.untilTick(); got != 20*time.Second {
		t.Fatalf("next tick in %s, want when the minutes change", got)
	}
	now = reset.Add(-61 * time.Second)
	h.settle(h.step(tickMsg{}))
	if foot := h.foot(); !strings.Contains(foot, "resets in 1m 01s") {
		t.Fatalf("foot = %s, want the seconds once under an hour", foot)
	}
	if got := h.untilTick(); got != time.Second {
		t.Fatalf("next tick in %s, want a second", got)
	}
	asked := len(h.backend.quotaAsked)
	now = reset.Add(time.Second)
	h.settle(h.step(tickMsg{}))
	if foot := h.foot(); !strings.Contains(foot, "0% of 5-hour limit used") || strings.Contains(foot, "resets") {
		t.Fatalf("foot = %s, want the limit refilled the moment it resets", foot)
	}
	h.settle(h.follow())
	if len(h.backend.quotaAsked) <= asked {
		t.Fatal("the quota was not asked again after the reset")
	}
}

func TestTheUsagePageMarksTheAccountInUseNow(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "test", Label: "Test", Kind: "api", Configured: true}, {Name: "other", Label: "Other", Kind: "api", Configured: true}}
	})
	h.write("go")
	page := h.usagePage
	if page == nil {
		h.do("/usage", "")
		page = h.usagePage
	}
	inUse := h.usageInUse()
	if !slices.ContainsFunc(page.Entries, func(e *pages.UsageEntry) bool { return e.Provider == "test" && inUse(e) }) {
		t.Fatal("the provider in use is not marked")
	}
	if err := h.run.SetModel(t.Context(), "other/x"); err != nil {
		t.Fatal(err)
	}
	inUse = h.usageInUse()
	if slices.ContainsFunc(page.Entries, func(e *pages.UsageEntry) bool { return e.Provider == "test" && inUse(e) }) ||
		!slices.ContainsFunc(page.Entries, func(e *pages.UsageEntry) bool { return e.Provider == "other" && inUse(e) }) {
		t.Fatal("the mark did not move with the model")
	}
}

func TestTheBranchFollowsACheckoutElsewhere(t *testing.T) {
	now := time.Now()
	branch := "main"
	h := newHands(t, func(o *Options, _ *fakeBackend, _ *fakeConfig) {
		o.Branch = func(context.Context, string) string { return branch }
	})
	h.now = func() time.Time { return now }
	h.settle(nil)
	if foot := h.foot(); !strings.Contains(foot, "(main)") {
		t.Fatalf("foot = %s", foot)
	}
	branch = "feature"
	now = now.Add(branchEvery + time.Second)
	h.settle(h.step(tickMsg{}))
	if foot := h.foot(); !strings.Contains(foot, "(feature)") {
		t.Fatalf("foot = %s, want the branch checked out since", foot)
	}
	branch = "fix"
	h.write("go")
	h.happen(eventTurnEnd, nil)
	if foot := h.foot(); !strings.Contains(foot, "(fix)") {
		t.Fatalf("foot = %s, want the branch read again after a turn", foot)
	}
}

func TestAScreenLeavesTheModelAndEffortToTheSettings(t *testing.T) {
	cfg := newFakeConfig()
	cfg.chains = []settings.ConfigSlot{{Name: "home", List: []string{"test/one"}}}
	cfg.entries["default.effort"] = settings.Entry{Def: settings.Def{Key: "default.effort"}, Value: "low"}
	screens := NewScreens(t.Context(), Options{Config: cfg}, nil)
	if opts := screens.begin(view.Begin{}); opts.Model != "" || opts.Effort != "" {
		t.Fatalf("options = model %q effort %q, want none: a run given none follows the settings", opts.Model, opts.Effort)
	}
	if opts := screens.begin(view.Begin{Effort: "high", Pin: "test/two"}); opts.Effort != "high" || opts.Pin != "test/two" {
		t.Fatalf("options = effort %q pin %q, want what the frontend asked for", opts.Effort, opts.Pin)
	}
}

func TestFootSeparatesTheCurrentOrchestratorFromThePreferredModelAndWorker(t *testing.T) {
	h := newHands(t, nil)
	h.write("go")
	h.run.setActivity(core.Activity{Models: core.ModelStatus{
		Current: "test/two", Lead: "test/one", Leader: "Coding orchestrator", Worker: "test/worker",
	}})
	h.settle(nil)
	for _, want := range []string{"Coding orchestrator (test) two", "preferred (test) one", "Latest worker (test) worker"} {
		if !strings.Contains(h.foot(), want) {
			t.Errorf("missing %q in %q", want, h.foot())
		}
	}
	if got := h.quotaModels(); !slices.Equal(got, []string{"test/two", "test/worker"}) {
		t.Fatalf("quota requested for %v", got)
	}
}
