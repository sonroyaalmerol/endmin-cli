package pages

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
)

func TestUsagePageSortsPlansByHowTheyArePaid(t *testing.T) {
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.Local)
	page := &UsagePage{Entries: []*UsageEntry{
		{Provider: "claude-oauth", Label: "Claude OAuth", Quota: core.ProviderQuota{Fetched: now.Add(-2 * time.Minute), Groups: []agent.QuotaGroup{{
			Kind: agent.PlanSubscription,
			Buckets: []agent.QuotaBucket{
				{Window: "weekly", Remaining: 0.46, Reset: now.Add(5*24*time.Hour + 3*time.Hour)},
				{Window: "5h", Remaining: 1},
			},
		}}}},
		{Provider: "deepseek", Label: "DeepSeek", Quota: core.ProviderQuota{Fetched: now, Groups: []agent.QuotaGroup{{
			Kind: agent.PlanBalance, Balance: &agent.Balance{Currency: "USD", Amount: 3.36},
		}}}},
		{Provider: "zai-coding", Label: "Z.ai Coding Plan", Err: errors.New("502 Bad Gateway")},
		{Provider: "groq", Label: "Groq"},
	}}
	inUse := func(e *UsageEntry) bool { return e.Provider == "claude-oauth" }
	data, err := json.Marshal(page.Nodes(&clock.Frame{Now: now}, inUse))
	must.OK(t, err)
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
