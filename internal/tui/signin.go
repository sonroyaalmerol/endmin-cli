package tui

import (
	"context"
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	signInHint    = "enter connect · ctrl+y copy link · ctrl+o open browser · esc cancel"
	signInOpening = "Opening this page in your browser. Sign in there, then paste the code it shows."
	signInByHand  = "Open this page in a browser, sign in, then paste the code it shows."
	signInCopied  = "The link is on the clipboard. Sign in, then paste the code the page shows."
)

// browserMsg says that the browser could not be opened.
type browserMsg struct{ err error }

// signIn shows a sign-in on a provider's web page.
func (a *ui) signIn(login settings.OAuthLogin) tea.Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return a.commitCmd()
	}
	link, err := login.Start()
	if err != nil {
		a.notice("error", login.Explain(err))
		return a.commitCmd()
	}
	a.openAsk(askState{
		prompt: "Sign in: " + login.Label(),
		doc:    signInByHand,
		hint:   signInHint,
		link:   link,
		onSubmit: func(code string) tea.Cmd {
			return func() tea.Msg {
				account, err := login.Complete(a.ctx, code)
				if err != nil {
					return configResultMsg{level: "error", text: login.Explain(err)}
				}
				if account == "" {
					account = login.Label()
				}
				return configResultMsg{level: "success", text: "Connected as " + account, next: a.loadModels}
			}
		},
	}, "")
	return a.openLink(link)
}

// openLink opens the link of the dialog on screen in the browser.
func (a *ui) openLink(link string) tea.Cmd {
	open := a.opts.OpenURL
	if open == nil {
		return nil
	}
	a.signInNote(signInOpening)
	ctx := a.ctx
	return func() tea.Msg {
		if err := open(ctx, link); err != nil {
			return browserMsg{err: err}
		}
		return nil
	}
}

func (a *ui) browserFailed(msg browserMsg) {
	note := signInByHand
	if !errors.Is(msg.err, desktop.ErrNoBrowser) {
		note = "The browser did not open (" + msg.err.Error() + "). " + note
	}
	a.signInNote(note)
}

func (a *ui) copyLink(link string) tea.Cmd {
	a.signInNote(signInCopied)
	return a.copyText(link)
}

func (a *ui) signInNote(text string) {
	if d, ok := a.overlay.Top().(*Ask); ok && d.Link != "" {
		d.Doc = text
	}
}

// linkRows is a link over as many rows as it takes. Each row is a hyperlink
// to the whole of it, so a terminal opens or copies all of it from any row.
func linkRows(st *Styles, link string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(link, max(width, 1), true), "\n")
	for n, row := range rows {
		rows[n] = ansi.SetHyperlink(link, "id=signin") + st.Base.Accent.Render(row) + ansi.ResetHyperlink()
	}
	return rows
}

// copyText puts text on the clipboard: through the terminal, which also
// reaches the user's own machine over ssh, and with the system's tool, as
// many terminals do not do it.
func (a *ui) copyText(text string) tea.Cmd {
	native := a.opts.Copy
	if native == nil {
		return tea.SetClipboard(text)
	}
	ctx := a.ctx
	return tea.Batch(tea.SetClipboard(text), func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, clipboardWait)
		defer cancel()
		// Where there is no tool, the terminal's way is what is left.
		if err := native(ctx, text); err != nil && !errors.Is(err, desktop.ErrNoClipboard) {
			return configResultMsg{level: "warning", text: "the system's clipboard: " + err.Error()}
		}
		return nil
	})
}
