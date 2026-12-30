package preview

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// user is a host whose user gives one answer.
type user struct {
	spec.Host
	answer string
	asked  []risk.Level
}

func (u *user) HasUI() bool { return true }

func (u *user) Select(ctx context.Context, _ string, _ []string) (string, bool) {
	u.asked = append(u.asked, risk.Of(ctx))
	return u.answer, u.answer != ""
}

type shown struct{ public []bool }

func (s *shown) Open(_ context.Context, ask string, public bool) (preview.Preview, error) {
	s.public = append(s.public, public)
	return preview.Preview{Target: ask, Hint: "Turn it on.", Links: []preview.Link{
		{URL: "http://localhost:3000", For: "a browser on this machine"},
		{URL: "https://box.ts.net:3000", For: "the tailnet", Yours: true},
	}}, nil
}
func (s *shown) List() []preview.Preview { return nil }
func (s *shown) Stop(string) int         { return 0 }

func run(t *testing.T, deps adapter.Deps, params string) adapter.ToolResult {
	t.Helper()
	result, err := Tool(deps).Run(t.Context(), json.RawMessage(params), nil)
	must.OK(t, err)
	return result
}

func text(result adapter.ToolResult) string {
	raw, err := json.Marshal(result)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

func TestTheModelIsToldTheLinkForTheUser(t *testing.T) {
	got := text(run(t, adapter.Deps{Previews: &shown{}}, `{"action":"open","target":"3000"}`))
	yours, other := strings.Index(got, "works from where they are now: https://box.ts.net:3000"), strings.Index(got, "http://localhost:3000")
	if yours < 0 || other < yours || !strings.Contains(got, "Turn it on.") {
		t.Fatalf("told %s", got)
	}
}

func TestOnlyTheUserMakesAPreviewPublic(t *testing.T) {
	for answer, opened := range map[string]int{optionShare: 1, optionNo: 0, risk.Safer: 0, "": 0} {
		host, previews := &user{answer: answer}, &shown{}
		run(t, adapter.Deps{Host: host, Previews: previews}, `{"action":"open","target":"3000","public":true}`)
		if len(previews.public) != opened {
			t.Errorf("%q: opened %d, want %d", answer, len(previews.public), opened)
		}
		// Extreme is more than /afk agrees to unless told otherwise.
		if len(host.asked) != 1 || host.asked[0] != risk.Extreme {
			t.Errorf("%q: asked %v", answer, host.asked)
		}
	}
	host := &user{}
	run(t, adapter.Deps{Host: host, Previews: &shown{}}, `{"action":"open","target":"3000"}`)
	if len(host.asked) != 0 {
		t.Error("a preview only for the user was asked about")
	}
}
