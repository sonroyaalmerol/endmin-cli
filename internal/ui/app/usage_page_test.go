package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestUsagePageSortsPlansByHowTheyArePaid(t *testing.T) {
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.Local)
	page := &usagePage{entries: []*usageEntry{
		{provider: "claude-oauth", label: "Claude OAuth", quota: core.ProviderQuota{Fetched: now.Add(-2 * time.Minute), Groups: []agent.QuotaGroup{{
			Kind: agent.PlanSubscription,
			Buckets: []agent.QuotaBucket{
				{Window: "weekly", Remaining: 0.46, Reset: now.Add(5*24*time.Hour + 3*time.Hour)},
				{Window: "5h", Remaining: 1},
			},
		}}}},
		{provider: "deepseek", label: "DeepSeek", quota: core.ProviderQuota{Fetched: now, Groups: []agent.QuotaGroup{{
			Kind: agent.PlanBalance, Balance: &agent.Balance{Currency: "USD", Amount: 3.36},
		}}}},
		{provider: "zai-coding", label: "Z.ai Coding Plan", err: errors.New("502 Bad Gateway")},
		{provider: "groq", label: "Groq"},
	}}
	inUse := func(e *usageEntry) bool { return e.provider == "claude-oauth" }
	data, err := json.Marshal(page.nodes(&clock.Frame{Now: now}, inUse))
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for _, want := range []string{
		`"label":"Subscriptions"`, `"label":"Prepaid balances"`,
		`"label":"Weekly limit"`, `"text":"54% used"`, `resets Thu 7:00pm (in 5 days 3h)`,
		`"label":"5-hour limit"`, `the clock starts with your next request`,
		`"detail":"in use now"`, `$3.36`,
		`could not check: 502 Bad Gateway`,
		`Groq: these providers do not tell apps how much is left`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	if strings.Index(out, `"label":"5-hour limit"`) > strings.Index(out, `"label":"Weekly limit"`) {
		t.Error("the shorter limit should come first")
	}
}

func TestFootSummarySaysWhatRunsOutFirst(t *testing.T) {
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.Local)
	cases := []struct {
		quota core.Quota
		want  string
		tone  view.Tone
	}{
		{core.Quota{Group: "claude-oauth/claude-oauth", Buckets: []agent.QuotaBucket{{Window: "5h", Remaining: 0.9, Reset: now.Add(time.Hour)}, {Window: "weekly", Remaining: 0.05, Reset: now.Add(2*time.Hour + 30*time.Minute)}}},
			"Claude OAuth: 95% of weekly limit used · resets in 2h 30m", view.Error},
		{core.Quota{Group: "deepseek/deepseek", Kind: agent.PlanBalance, Balance: &agent.Balance{Currency: "USD", Amount: 3.36}},
			"DeepSeek: $3.36 credit left", view.Dim},
	}
	for _, tc := range cases {
		spans := quotaSummary(tc.quota, &clock.Frame{Now: now})
		var got strings.Builder
		for _, span := range spans {
			got.WriteString(span.Text)
		}
		if got.String() != tc.want || spans[1].Tone != tc.tone {
			t.Errorf("summary = %q (%s), want %q (%s)", got.String(), spans[1].Tone, tc.want, tc.tone)
		}
	}
}

func TestAQuietRunSaysItStillWorks(t *testing.T) {
	now := time.Now()
	h := newHands(t, nil)
	h.now = func() time.Time { return now }
	h.write("fix the parser")
	h.run.setActivity(core.Activity{Busy: true, LastSign: now.Add(-time.Minute)})
	h.settle(nil)
	h.sees("Still working, no output for", "nothing needed from you")
	h.run.setActivity(core.Activity{Busy: true, WaitingForUser: true})
	h.settle(nil)
	h.sees("Your turn: answer the question above")
}
