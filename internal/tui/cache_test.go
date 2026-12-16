package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestTheFooterShowsTheStatusCoreKeeps(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	run.setActivity(core.Activity{Usage: core.Usage{Context: 50_000, Window: 200_000, Input: 120_000, Output: 3_000, Estimated: true}})
	plain := stripped(m.View().Content)
	for _, want := range []string{"↑~120k", "↓~3k", "~25%/200k"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("the footer lacks %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, cacheColdLabel) {
		t.Fatalf("a warm cache shows as cold:\n%s", plain)
	}
	run.setActivity(core.Activity{Cache: core.Cache{Cold: true}})
	view := m.View().Content
	if !strings.Contains(view, m.st.Footer.Warning.Render(cacheColdLabel)) {
		t.Fatalf("a cold cache shows no warning:\n%s", stripped(view))
	}
}
