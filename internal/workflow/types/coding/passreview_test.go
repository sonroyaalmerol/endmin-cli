package coding

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestMarkdownVerdict(t *testing.T) {
	cases := []struct {
		text string
		want spec.Outcome
	}{
		{"## Verdict\napprove\n\n## Findings\nnone", spec.OutcomeApprove},
		{"I checked the diff.\n\n## Verdict\n\n**changes**\n\n## Findings\na.go:1", spec.OutcomeChanges},
		{"**Verdict:** Blocked.", spec.OutcomeBlocked},
		{"# VERDICT: changes requested", spec.OutcomeChanges},
		{"## Verdict\nlooks fine to me", ""},
		{"The verdict is approve.", ""},
		{"## Findings\nnone", ""},
	}
	for _, c := range cases {
		got, ok := markdownVerdict(c.text)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("markdownVerdict(%q) = %q, %v; want %q", c.text, got, ok, c.want)
		}
	}
}
