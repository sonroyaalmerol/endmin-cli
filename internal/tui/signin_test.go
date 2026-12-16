package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const longLink = "https://accounts.example.test/o/oauth2/auth?client_id=1234567890-abcdefghijklmnop.apps.example.test&code_challenge=aVeryLongChallengeThatDoesNotFit&code_challenge_method=S256&redirect_uri=https%3A%2F%2Fexample.test%2Fcallback&scope=openid+email&state=xyz"

// signingIn is an app with the sign-in dialog open, and what it opened and
// copied.
func signingIn(t *testing.T, openErr error) (m Model, opened, copied *[]string) {
	m, cfg := newDialogApp(t)
	cfg.agyReady, cfg.agyURL, cfg.agyEmail = true, longLink, "me@example.com"
	opened, copied = new([]string), new([]string)
	m.ui.opts.OpenURL = func(_ context.Context, link string) error {
		*opened = append(*opened, link)
		return openErr
	}
	m.ui.opts.Copy = func(_ context.Context, text string) error {
		*copied = append(*copied, text)
		return nil
	}
	return runCommand(t, m, "/login antigravity"), opened, copied
}

func TestSigningInOpensTheBrowserAndShowsTheWholeLink(t *testing.T) {
	m, opened, copied := signingIn(t, nil)
	if len(*opened) != 1 || (*opened)[0] != longLink {
		t.Fatalf("opened %q", *opened)
	}
	ask := askTop(m)
	if ask == nil || !strings.Contains(ask.Doc, "in your browser") {
		t.Fatalf("dialog = %+v", ask)
	}
	shown := ""
	for _, row := range linkRows(&m.ui.st, longLink, 40) {
		if !strings.Contains(row, longLink) {
			t.Errorf("a row does not link to the whole address: %q", row)
		}
		shown += stripped(row)
	}
	if shown != longLink {
		t.Fatalf("the rows show %q", shown)
	}
	m = step(t, m, ctrlKey('y'))
	if len(*copied) != 1 || (*copied)[0] != longLink {
		t.Fatalf("copied %q", *copied)
	}
	m = step(t, m, ctrlKey('o'))
	if len(*opened) != 2 || askTop(m) == nil {
		t.Fatalf("opened %q; dialog %v", *opened, askTop(m))
	}
}

func TestWithoutABrowserTheDialogSaysWhatToDo(t *testing.T) {
	for err, want := range map[error]string{
		desktop.ErrNoBrowser:        signInByHand,
		errors.New("exit status 3"): "did not open (exit status 3)",
	} {
		m, _, _ := signingIn(t, err)
		if ask := askTop(m); ask == nil || !strings.Contains(ask.Doc, want) {
			t.Errorf("%v: dialog = %+v", err, ask)
		}
	}
}

// returning is a sign-in whose page comes back by itself, to one of two
// accounts.
type returning struct {
	came   chan string
	picked *string
}

func (returning) Name() string                               { return "example" }
func (returning) Label() string                              { return "Example" }
func (returning) Todo() (string, bool)                       { return "Sign in there.", false }
func (returning) Explain(err error) string                   { return err.Error() }
func (returning) Start(context.Context) (string, error)      { return longLink, nil }
func (r returning) Wait(ctx context.Context) (string, error) { return <-r.came, ctx.Err() }
func (r returning) Complete(_ context.Context, code string) (settings.SignedIn, error) {
	pick := func(name string) settings.AccountChoice {
		return settings.AccountChoice{Label: name, Pick: func(context.Context) (string, error) {
			*r.picked = code + " " + name
			return name, nil
		}}
	}
	return settings.SignedIn{Choices: []settings.AccountChoice{pick("Me"), pick("Work")}}, nil
}

func TestAPageThatComesBackFinishesTheSignIn(t *testing.T) {
	m, _ := newDialogApp(t)
	picked := ""
	login := returning{came: make(chan string, 1), picked: &picked}
	if cmd := m.ui.signIn(login); cmd == nil || askTop(m) == nil {
		t.Fatal("no dialog")
	}
	if cmd := m.ui.cameBack(cameBackMsg{link: "https://other.test", code: "x"}); cmd != nil || askTop(m) == nil {
		t.Fatal("another sign-in finished this one")
	}
	m = step(t, m, cameBackMsg{link: longLink, code: "the-code"})
	sel := m.ui.topSelector()
	if sel == nil || askTop(m) != nil {
		t.Fatal("the accounts are not offered")
	}
	m = step(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	step(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if picked != "the-code Work" {
		t.Fatalf("picked %q", picked)
	}
}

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
