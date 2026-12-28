package app

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
)

func TestLocalCommand(t *testing.T) {
	cases := []struct {
		text string
		name string
		arg  string
		ok   bool
	}{
		{"/model fast", "/model", "fast", true},
		{"/quit", "/quit", "", true},
		{"/metrics", "/metrics", "", true},
		{"/daemon", "/daemon", "", true},
		{"/daemon status", "/daemon", "status", true},
		{"/workflow", "", "", false},
		{"hello", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		name, arg, ok := localCommand(tc.text)
		if name != tc.name || arg != tc.arg || ok != tc.ok {
			t.Fatalf("localCommand(%q) = %q %q %v", tc.text, name, arg, ok)
		}
	}
}

func TestInspectionShortcutsOpenTheRequestedTab(t *testing.T) {
	a := &App{ctx: t.Context()}
	for name, want := range map[string]dashboard.Tab{"/trace": dashboard.Trace, "/context": dashboard.Context} {
		command, arg, ok := localCommand(name)
		if !ok {
			t.Fatalf("unknown command %s", name)
		}
		a.local(command, arg)
		if a.metricsPage == nil || a.metricsPage.Tab() != want {
			t.Fatalf("%s did not open tab %d", name, want)
		}
	}
}
