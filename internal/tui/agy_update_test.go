package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestUpdateAgySaysWhatHappened(t *testing.T) {
	for name, tc := range map[string]struct {
		out  settings.AgyUpdate
		want string
	}{
		"updated":   {settings.AgyUpdate{Before: "1.0", After: "1.1"}, "updated agy from 1.0 to 1.1"},
		"latest":    {settings.AgyUpdate{Before: "1.1", After: "1.1"}, "already the latest"},
		"installed": {settings.AgyUpdate{After: "1.1", Path: "/opt/agy", Installed: true, Restart: true}, "restart endmin"},
		"packaged":  {settings.AgyUpdate{Before: "1.0", Package: "antigravity-cli", Command: []string{"paru", "-Syu", "antigravity-cli"}}, "updates the rest of the system"},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := newTestApp(t)
			config := newFakeConfig()
			config.agyUpdate = tc.out
			m.ui.opts.Config = config
			m = step(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
			m.ed.setValue("/update-agy")
			m = step(t, m, enterKey())
			m.ui.relayout()
			if view := stripped(m.ui.view()); !strings.Contains(view, tc.want) {
				t.Fatalf("no %q in:\n%s", tc.want, view)
			}
		})
	}
}
