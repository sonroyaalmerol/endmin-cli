package settings

import "context"

// OAuthLogin is a sign-in on a provider's own web page: the user opens a
// link, signs in, and brings back a code. A frontend shows every one the same
// way, so a provider that gets one only has to be added to OAuthLogins.
type OAuthLogin interface {
	// Name is the provider's name, as in /login NAME.
	Name() string
	// Label is what the user knows it by.
	Label() string
	// Start begins a sign-in and returns the link to open.
	Start() (link string, err error)
	// Complete ends it with the code the user brought back, and returns the
	// account that is signed in.
	Complete(ctx context.Context, code string) (account string, err error)
	// Explain says in words for the user what went wrong.
	Explain(err error) string
}

// OAuthLogins are the sign-ins that work here.
func (s *ConfigService) OAuthLogins() []OAuthLogin {
	var out []OAuthLogin
	if s.AgyLoginAvailable() {
		out = append(out, agyLogin{s})
	}
	return out
}

type agyLogin struct{ s *ConfigService }

func (agyLogin) Name() string             { return "antigravity" }
func (agyLogin) Label() string            { return "Google account (antigravity)" }
func (agyLogin) Explain(err error) string { return AgyErrorMessage(err) }

func (l agyLogin) Start() (string, error) { return l.s.AgyStart() }

func (l agyLogin) Complete(ctx context.Context, code string) (string, error) {
	return l.s.AgyComplete(ctx, code)
}
