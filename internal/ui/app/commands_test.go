package app

import (
	"testing"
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
