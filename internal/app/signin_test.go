package app

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const longLink = "https://accounts.example.test/o/oauth2/auth?client_id=1234567890-abcdefghijklmnop.apps.example.test&code_challenge=aVeryLongChallengeThatDoesNotFit&code_challenge_method=S256&redirect_uri=https%3A%2F%2Fexample.test%2Fcallback&scope=openid+email&state=xyz"

func TestOneProviderWithSeveralWaysIsListedOnce(t *testing.T) {
	ways := []settings.OAuthLogin{fakeLogin{}, named{"cloudflare-models"}, named{"cloudflare-ops"}}
	items := signInItems(ways)
	if len(items) != 2 || items[1].ID != "cloudflare" || items[1].Label != "Sign in: Cloudflare" {
		t.Fatalf("items = %+v", items)
	}
	if got := signInWays(ways, "cloudflare"); len(got) != 2 {
		t.Fatalf("%d ways", len(got))
	}
}

type named struct{ name string }

func (n named) Name() string                        { return n.name }
func (n named) Label() string                       { return n.name }
func (named) Todo() (string, bool)                  { return "", true }
func (named) Explain(err error) string              { return err.Error() }
func (named) Start(context.Context) (string, error) { return longLink, nil }
func (named) Complete(context.Context, string) (settings.SignedIn, error) {
	return settings.SignedIn{}, nil
}

func TestAQuotaPoolIsNamedOnce(t *testing.T) {
	for group, want := range map[string]string{"ollama-cloud/ollama-cloud": "Ollama Cloud", "antigravity/Gemini Models": "Antigravity Gemini Models", "zai": "Z.ai"} {
		if got := quotaPool(group); got != want {
			t.Errorf("%s: %q", group, got)
		}
	}
}
