package agyhost

import "testing"

func TestParseCommand(t *testing.T) {
	cases := map[string]struct {
		name  string
		args  string
		isCmd bool
	}{
		"/mwp":                             {name: "mwp", isCmd: true},
		"/mwp task text":                   {name: "mwp", args: "task text", isCmd: true},
		"/mwp-next --auto":                 {name: "mwp-next", args: "--auto", isCmd: true},
		"/mwp-override  two  words ":       {name: "mwp-override", args: " two  words ", isCmd: true},
		"/model-replacement-clear primary": {name: "model-replacement-clear", args: "primary", isCmd: true},
		"/unknown x":                       {},
		"/":                                {},
		"MWP Research (run-abc123). Read":  {},
		"":                                 {},
		" Operator override: x":            {},
	}
	for text, want := range cases {
		name, args, ok := parseCommand(text)
		if ok != want.isCmd || name != want.name || args != want.args {
			t.Fatalf("parseCommand(%q) = %q, %q, %v; want %q, %q, %v", text, name, args, ok, want.name, want.args, want.isCmd)
		}
	}
}
