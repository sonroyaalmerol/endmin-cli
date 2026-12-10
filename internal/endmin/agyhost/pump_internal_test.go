package agyhost

import "testing"

func TestParseCommand(t *testing.T) {
	cases := map[string]struct {
		name  string
		args  string
		isCmd bool
	}{
		"/workflow":                          {name: "workflow", isCmd: true},
		"/workflow task text":                {name: "workflow", args: "task text", isCmd: true},
		"/workflow-next --auto":              {name: "workflow-next", args: "--auto", isCmd: true},
		"/workflow-override  two  words ":    {name: "workflow-override", args: " two  words ", isCmd: true},
		"/model-replacement-clear primary":   {name: "model-replacement-clear", args: "primary", isCmd: true},
		"/unknown x":                         {},
		"/":                                  {},
		"Endmin Research (run-abc123). Read": {},
		"":                                   {},
		" Operator override: x":              {},
	}
	for text, want := range cases {
		name, args, ok := parseCommand(text)
		if ok != want.isCmd || name != want.name || args != want.args {
			t.Fatalf("parseCommand(%q) = %q, %q, %v; want %q, %q, %v", text, name, args, ok, want.name, want.args, want.isCmd)
		}
	}
}
