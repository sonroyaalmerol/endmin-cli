package tailnet

import "testing"

func TestOnlyTheOwnerOrTheAllowedComeIn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		allow        []string
		owner, login string
		tagged, want bool
	}{
		{"the owner", nil, "me@example.com", "me@example.com", false, true},
		{"someone else on the tailnet", nil, "me@example.com", "you@example.com", false, false},
		{"anyone while the owner is unknown", nil, "", "me@example.com", false, false},
		{"nobody at all", nil, "", "", false, false},
		{"a tagged machine", nil, "me@example.com", "me@example.com", true, false},
		{"a tagged machine on a tagged node", nil, "", "tagged-devices", true, false},
		{"an allowed login", []string{"You@example.com"}, "me@example.com", "you@example.com", false, true},
		{"the owner when others are named", []string{"you@example.com"}, "me@example.com", "me@example.com", false, false},
		{"a tagged machine that is named", []string{"tagged-devices"}, "", "tagged-devices", true, false},
	} {
		if got := admits(tc.allow, tc.owner, tc.login, tc.tagged); got != tc.want {
			t.Errorf("%s: admitted = %v, want %v", tc.name, got, tc.want)
		}
	}
}
