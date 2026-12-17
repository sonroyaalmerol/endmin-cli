package app

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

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
func (a *App) signInTo(ways []settings.OAuthLogin) Cmd {
	if len(ways) == 1 {
		return a.signIn(ways[0])
	}
	items := make([]DialogItem, len(ways))
	for i, way := range ways {
		items[i] = DialogItem{ID: way.Name(), Label: way.Label()}
	}
	a.choose("Sign in", items, false, func(item DialogItem) Cmd {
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
func (a *App) signIn(login settings.OAuthLogin) Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return nil
	}
	ctx, cancel := context.WithCancel(a.ctx)
	return func() Msg {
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
func (a *App) signInStarted(msg signInStartedMsg) Cmd {
	ctx, cancel, login, link := msg.ctx, msg.cancel, msg.login, msg.link
	if msg.err != nil {
		cancel()
		a.notice("error", login.Explain(msg.err))
		return nil
	}
	if a.promptPending() {
		cancel()
		a.notice("warning", "finish the pending prompt first, then sign in again")
		if page, ok := login.(settings.SelfReturning); ok {
			// It waits for nobody: this gives up the address it listens at.
			return Batch(func() Msg {
				if _, err := page.Wait(ctx); err != nil {
					return nil
				}
				return nil
			})
		}
		return nil
	}
	complete := func(code string) Cmd {
		cancel()
		return func() Msg {
			done, err := login.Complete(a.ctx, code)
			if err == nil && len(done.Choices) > 0 {
				return configResultMsg{next: func() Cmd { return a.chooseAccount(login, done.Choices) }}
			}
			return a.signedIn(login, done.Account, err)
		}
	}
	todo, secret := login.Todo()
	a.openAsk(askState{
		prompt:   "Sign in: " + login.Label(),
		doc:      todo,
		link:     link,
		secret:   secret,
		onSubmit: complete,
		onCancel: func() Cmd { cancel(); return nil },
	}, "")
	if ask, ok := a.overlay.Top().(*Ask); ok {
		ask.Opens = true
	}
	page, ok := login.(settings.SelfReturning)
	if !ok {
		return nil
	}
	return func() Msg {
		code, err := page.Wait(ctx)
		if err != nil {
			return nil // the user can still paste it
		}
		return cameBackMsg{link: link, code: code}
	}
}

// cameBack goes on with a sign-in unless the user left it.
func (a *App) cameBack(msg cameBackMsg) Cmd {
	d, ok := a.overlay.Top().(*Ask)
	if !ok || d.Link != msg.link {
		return nil
	}
	return a.submitAsk(d.ID(), msg.code)
}

func (a *App) signedIn(login settings.OAuthLogin, account string, err error) Msg {
	if err != nil {
		return configResultMsg{level: "error", text: login.Explain(err)}
	}
	if account == "" {
		account = login.Label()
	}
	return configResultMsg{level: "success", text: "Connected as " + account, next: a.loadModels}
}

// chooseAccount finishes a sign-in that reaches several accounts.
func (a *App) chooseAccount(login settings.OAuthLogin, choices []settings.AccountChoice) Cmd {
	items := make([]DialogItem, len(choices))
	for i, choice := range choices {
		items[i] = DialogItem{ID: strconv.Itoa(i), Label: choice.Label}
	}
	a.choose("Which account?", items, len(items) > 10, func(item DialogItem) Cmd {
		return func() Msg {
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
