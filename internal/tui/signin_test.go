package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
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
