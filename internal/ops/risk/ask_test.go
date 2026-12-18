package risk_test

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

type user struct {
	answer string
	ok     bool
	level  risk.Level
}

func (u *user) Select(ctx context.Context, _ string, _ []string) (string, bool) {
	u.level = risk.Of(ctx)
	return u.answer, u.ok
}

func TestOnlyAYesApproves(t *testing.T) {
	for _, c := range []struct {
		user user
		want risk.Verdict
		told string
	}{
		{user{answer: "Run it", ok: true}, risk.Approved, "no"},
		{user{answer: "Run it"}, risk.Refused, "no"},
		{user{answer: "Don't", ok: true}, risk.Refused, "no"},
		{user{answer: "something else", ok: true}, risk.Refused, "no"},
		{user{answer: risk.Safer, ok: true}, risk.SaferWanted, risk.SaferWay},
	} {
		got := risk.Ask(t.Context(), &c.user, risk.Extreme, "Run it?", "Run it", "Don't")
		if got != c.want || got.Told("no") != c.told || c.user.level != risk.Extreme {
			t.Errorf("%+v: %v, told %q", c.user, got, got.Told("no"))
		}
	}
}
