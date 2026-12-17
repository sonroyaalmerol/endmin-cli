package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/desktop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	signInHint    = "enter connect · ctrl+y copy link · ctrl+o open browser · esc cancel"
	signInOpening = "Opening this page in your browser. "
	signInByHand  = "Open this page in a browser. "
	signInCopied  = "The link is on the clipboard. "
)

// browserMsg says that the browser could not be opened.
type browserMsg struct{ err error }

// cameBackMsg is what a sign-in page brought back by itself.
type cameBackMsg struct{ link, code string }

// signInWays are the ways to sign in to a provider.
func signInWays(logins []settings.OAuthLogin, provider string) []settings.OAuthLogin {
	var ways []settings.OAuthLogin
	for _, login := range logins {
		if login.Name() == provider || strings.HasPrefix(login.Name(), provider+"-") {
			ways = append(ways, login)
		}
	}
	return ways
}

// signInItems has one entry for each provider that can be signed in to.
func signInItems(logins []settings.OAuthLogin) []DialogItem {
	var items []DialogItem
	for _, login := range logins {
		provider, _, _ := strings.Cut(login.Name(), "-")
		if slices.ContainsFunc(items, func(item DialogItem) bool { return item.ID == provider }) {
			continue
		}
		label := login.Label()
		if len(signInWays(logins, provider)) > 1 {
			label = llm.ProviderLabel(provider)
		}
		items = append(items, DialogItem{ID: provider, Label: "Sign in: " + label})
	}
	return items
}

// signInTo signs in to a provider, asking how when there are several ways.
func (a *ui) signInTo(ways []settings.OAuthLogin) tea.Cmd {
	if len(ways) == 1 {
		return a.signIn(ways[0])
	}
	items := make([]DialogItem, len(ways))
	for i, way := range ways {
		items[i] = DialogItem{ID: way.Name(), Label: way.Label()}
	}
	a.choose("Sign in", items, false, func(item DialogItem) tea.Cmd {
		for _, way := range ways {
			if way.Name() == item.ID {
				return a.signIn(way)
			}
		}
		return nil
	})
	return nil
}

// signIn shows a sign-in on a provider's web page.
func (a *ui) signIn(login settings.OAuthLogin) tea.Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return a.commitCmd()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	return func() tea.Msg {
		link, err := login.Start(ctx)
		return signInStartedMsg{login: login, link: link, err: err, ctx: ctx, cancel: cancel}
	}
}

// signInStartedMsg is a sign-in whose page is ready to open.
type signInStartedMsg struct {
	login  settings.OAuthLogin
	link   string
	err    error
	ctx    context.Context
	cancel context.CancelFunc
}

// signInStarted shows the sign-in, unless another dialog opened meanwhile.
func (a *ui) signInStarted(msg signInStartedMsg) tea.Cmd {
	ctx, cancel, login, link := msg.ctx, msg.cancel, msg.login, msg.link
	if msg.err != nil {
		cancel()
		a.notice("error", login.Explain(msg.err))
		return a.commitCmd()
	}
	if a.promptPending() {
		cancel()
		a.notice("warning", "finish the pending prompt first, then sign in again")
		if page, ok := login.(settings.SelfReturning); ok {
			// It waits for nobody: this gives up the address it listens at.
			return tea.Batch(a.commitCmd(), func() tea.Msg {
				if _, err := page.Wait(ctx); err != nil {
					return nil
				}
				return nil
			})
		}
		return a.commitCmd()
	}
	complete := func(code string) tea.Cmd {
		cancel()
		return func() tea.Msg {
			done, err := login.Complete(a.ctx, code)
			if err == nil && len(done.Choices) > 0 {
				return configResultMsg{next: func() tea.Cmd { return a.chooseAccount(login, done.Choices) }}
			}
			return a.signedIn(login, done.Account, err)
		}
	}
	todo, secret := login.Todo()
	a.openAsk(askState{
		prompt:   "Sign in: " + login.Label(),
		doc:      signInByHand + todo,
		todo:     todo,
		hint:     signInHint,
		link:     link,
		secret:   secret,
		onSubmit: complete,
		onCancel: func() tea.Cmd { cancel(); return nil },
	}, "")
	open := a.openLink(link)
	page, ok := login.(settings.SelfReturning)
	if !ok {
		return open
	}
	return tea.Batch(open, func() tea.Msg {
		code, err := page.Wait(ctx)
		if err != nil {
			return nil // the user can still paste it
		}
		return cameBackMsg{link: link, code: code}
	})
}

// cameBack goes on with a sign-in unless the user left it.
func (a *ui) cameBack(msg cameBackMsg) tea.Cmd {
	d, ok := a.overlay.Top().(*Ask)
	if !ok || d.Link != msg.link {
		return nil
	}
	return a.submitAsk(d.ID(), msg.code)
}

func (a *ui) signedIn(login settings.OAuthLogin, account string, err error) tea.Msg {
	if err != nil {
		return configResultMsg{level: "error", text: login.Explain(err)}
	}
	if account == "" {
		account = login.Label()
	}
	return configResultMsg{level: "success", text: "Connected as " + account, next: a.loadModels}
}

// chooseAccount finishes a sign-in that reaches several accounts.
func (a *ui) chooseAccount(login settings.OAuthLogin, choices []settings.AccountChoice) tea.Cmd {
	items := make([]DialogItem, len(choices))
	for i, choice := range choices {
		items[i] = DialogItem{ID: strconv.Itoa(i), Label: choice.Label}
	}
	a.choose("Which account?", items, len(items) > 10, func(item DialogItem) tea.Cmd {
		return func() tea.Msg {
			at, err := strconv.Atoi(item.ID)
			if err != nil {
				return nil
			}
			account, err := choices[at].Pick(a.ctx)
			return a.signedIn(login, account, err)
		}
	})
	return nil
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
		d.Doc = text + d.Todo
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
