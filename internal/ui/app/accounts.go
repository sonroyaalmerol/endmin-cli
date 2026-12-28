package app

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
)

const (
	dialogAccounts = "accounts"

	accountUsage      = "usage: /account [provider [account]]"
	accountNamePrompt = "Account name"

	accountDefaultFieldCount = 3

	accountActionDefault = "default"
	accountActionRename  = "rename"
	accountActionSignIn  = "signin"
	accountActionForget  = "forget"

	levelInfo    = "info"
	levelError   = "error"
	levelWarning = pages.LevelWarning
	levelSuccess = "success"

	accountsPrefix      = "accounts: "
	accountActionPrefix = "account: "
	unknownProviderMsg  = "unknown provider "
)

// accountFor is the account of provider the run uses, or the next run will;
// empty when that is the default.
func (a *App) accountFor(provider string) string {
	choice := a.modelStatus().Accounts[provider]
	if choice == "" || choice == a.defaultAccountSlug(provider) {
		return ""
	}
	return choice
}

func (a *App) accountFootSuffix(model string) string {
	provider, _, ok := pages.SplitModelID(model)
	if !ok {
		return ""
	}
	choice := a.accountFor(provider)
	if choice == "" {
		return ""
	}
	return " · " + provider + " " + choice + " (switched from " + a.defaultAccountSlug(provider) + ")"
}

func (a *App) defaultAccountSlug(provider string) string {
	if svc := a.opts.Config; svc != nil {
		if accounts, err := svc.Accounts(provider); err == nil {
			if slug := defaultSlugOf(accounts); slug != "" {
				return slug
			}
		}
	}
	return settings.DefaultAccount
}

func providerAccountLabel(status settings.AccountStatus) string {
	if status.Name != "" {
		return status.Name
	}
	return status.Slug
}

func defaultSlugOf(accounts []settings.AccountStatus) string {
	for _, account := range accounts {
		if account.Default {
			return account.Slug
		}
	}
	return ""
}

func accountBySlug(accounts []settings.AccountStatus, slug string) (settings.AccountStatus, bool) {
	for _, account := range accounts {
		if account.Slug == slug {
			return account, true
		}
	}
	return settings.AccountStatus{}, false
}

func findAccountByName(accounts []settings.AccountStatus, name string) (settings.AccountStatus, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return settings.AccountStatus{}, false
	}
	if strings.EqualFold(name, settings.DefaultAccount) {
		for _, account := range accounts {
			if account.Default {
				return account, true
			}
		}
	}
	for _, account := range accounts {
		if account.Slug == name {
			return account, true
		}
	}
	for _, account := range accounts {
		if account.Name != "" && strings.EqualFold(account.Name, name) {
			return account, true
		}
	}
	return settings.AccountStatus{}, false
}

func accountListText(accounts []settings.AccountStatus) string {
	labels := make([]string, 0, len(accounts))
	for _, account := range accounts {
		label := providerAccountLabel(account)
		if account.Default && label != settings.DefaultAccount {
			label += " (default)"
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

func (a *App) providerDisplayLabel(provider string) string {
	if status, ok := a.knownProviderStatus(provider); ok {
		return pages.ProviderLabel(status)
	}
	return provider
}

func (a *App) knownProviderStatus(provider string) (settings.ProviderStatus, bool) {
	svc := a.opts.Config
	if svc == nil {
		return settings.ProviderStatus{}, false
	}
	statuses, err := svc.Providers()
	if err != nil {
		return settings.ProviderStatus{}, false
	}
	for _, status := range statuses {
		if status.Name == provider {
			return status, true
		}
	}
	return settings.ProviderStatus{}, false
}

func (a *App) useBackendAccount(provider, account string) error {
	if a.opts.Backend == nil {
		return nil
	}
	return a.opts.Backend.UseAccount(provider, account)
}

func (a *App) rechooseAccount(provider, from, to string) {
	if a.modelStatus().Accounts[provider] != from {
		return
	}
	if err := a.useBackendAccount(provider, to); err != nil {
		a.notice(levelError, accountActionPrefix+err.Error())
	}
}

func (a *App) accountCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	fields := strings.Fields(arg)
	if len(fields) > 0 && fields[0] == "--default" {
		if len(fields) != accountDefaultFieldCount {
			a.notice(levelWarning, accountUsage)
			return nil
		}
		return a.defaultAccountCommand(fields[1], fields[2])
	}
	switch {
	case len(fields) == 0:
		a.openAccountProviders(nil)
		return nil
	case len(fields) == 1:
		return a.openProviderAccounts(fields[0], nil)
	default:
		return a.useAccountNamed(fields[0], fields[1])
	}
}

func (a *App) openAccountProviders(back func() Cmd) {
	svc := a.opts.Config
	if svc == nil {
		a.configUnavailable()
		return
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
		return
	}
	sortProviderStatuses(statuses)
	items := make([]overlay.DialogItem, 0, len(statuses))
	for _, status := range statuses {
		accounts, err := svc.Accounts(status.Name)
		if err != nil || len(accounts) == 0 {
			continue
		}
		items = append(items, overlay.DialogItem{
			ID:     status.Name,
			Label:  pages.ProviderLabel(status),
			Tag:    "[" + status.Name + "]",
			Value:  accountListText(accounts),
			Doc:    "Choose an account of " + pages.ProviderLabel(status) + ".",
			Search: status.Name + " " + status.Label,
		})
	}
	if len(items) == 0 {
		a.notice(levelInfo, "no provider has an account yet")
		return
	}
	a.chooseDialog(dialogAccounts, "Accounts", items, true, false, func(item overlay.DialogItem) Cmd {
		return a.openProviderAccounts(item.ID, back)
	})
	a.pick.onClose = back
}

func (a *App) openProviderAccounts(provider string, back func() Cmd) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	status, ok := a.knownProviderStatus(provider)
	if !ok {
		a.notice(levelWarning, unknownProviderMsg+provider)
		return nil
	}
	accounts, err := svc.Accounts(provider)
	if err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
		return nil
	}
	selected := a.accountFor(provider)
	if selected == "" {
		selected = defaultSlugOf(accounts)
	}
	items := make([]overlay.DialogItem, 0, len(accounts))
	for _, account := range accounts {
		items = append(items, accountDialogItem(account, selected))
	}
	label := pages.ProviderLabel(status)
	a.chooseDialog(dialogAccounts, "Accounts: "+label, items, true, false, func(item overlay.DialogItem) Cmd {
		account, ok := accountBySlug(accounts, item.ID)
		if !ok {
			return nil
		}
		return a.pickAccount(provider, account, back)
	})
	a.pick.keys = a.accountKeys(provider, back)
	a.pick.onClose = back
	if sel := a.topSelector(); sel != nil {
		sel.SetEmpty("no accounts yet · ctrl+a adds one")
		if selected != "" {
			sel.SetCursorID(selected)
		}
	}
	return nil
}

func accountDialogItem(account settings.AccountStatus, selected string) overlay.DialogItem {
	label := providerAccountLabel(account)
	item := overlay.DialogItem{
		ID:      account.Slug,
		Label:   label,
		Current: account.Slug == selected,
		Search:  account.Slug + " " + account.Name,
	}
	if account.Name != "" && account.Name != account.Slug {
		item.Tag = "[" + account.Slug + "]"
	}
	var parts []string
	if account.Default && label != settings.DefaultAccount {
		parts = append(parts, "default")
	}
	if account.Hint != "" {
		parts = append(parts, account.Hint)
	}
	if !account.Connected {
		parts = append(parts, "not connected")
	}
	if account.BaseURL != "" {
		parts = append(parts, "models: "+account.BaseURL)
	}
	item.Value = strings.Join(parts, " · ")
	doc := "Account " + account.Slug
	if account.Name != "" {
		doc = account.Name + " · account " + account.Slug
	}
	if account.Default && label != settings.DefaultAccount {
		doc += " · default"
	}
	if account.Connected {
		doc += " · connected"
	} else {
		doc += " · not connected"
	}
	if account.BaseURL != "" {
		doc += " · " + account.BaseURL
	}
	item.Doc = doc
	return item
}

func (a *App) accountKeys(provider string, back func() Cmd) []pickKey {
	return []pickKey{
		{key: "ctrl+a", label: "add account", do: func() Cmd { return a.addAccount(provider, "") }},
		{key: "ctrl+d", label: "make default", do: func() Cmd { return a.accountAction(provider, accountActionDefault, back) }},
		{key: "ctrl+r", label: "rename", do: func() Cmd { return a.accountAction(provider, accountActionRename, back) }},
		{key: "ctrl+l", label: "sign in again", do: func() Cmd { return a.accountAction(provider, accountActionSignIn, back) }},
		{key: "ctrl+x", label: "forget", do: func() Cmd { return a.accountAction(provider, accountActionForget, back) }},
	}
}

func (a *App) accountAction(provider, action string, back func() Cmd) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		a.notice(levelInfo, "no accounts to change")
		return nil
	}
	slug := item.ID
	reopen := func() Cmd { return a.openProviderAccounts(provider, back) }
	switch action {
	case accountActionDefault:
		return a.makeDefaultAccount(provider, slug, reopen)
	case accountActionRename:
		a.renameAccountPrompt(provider, slug, back)
		return nil
	case accountActionSignIn:
		return a.signInAccount(provider, slug)
	case accountActionForget:
		if err := svc.ForgetAccount(provider, slug); err != nil {
			a.notice(levelError, accountsPrefix+err.Error())
			return reopen()
		}
		a.rechooseAccount(provider, slug, "")
		a.notice(levelSuccess, "forgot the "+slug+" account of "+a.providerDisplayLabel(provider))
		return reopen()
	}
	return nil
}

func (a *App) renameAccountPrompt(provider, slug string, back func() Cmd) {
	reopen := func() Cmd { return a.openProviderAccounts(provider, back) }
	a.ask("New name for "+slug, false, "", func(value string) Cmd {
		svc := a.opts.Config
		newSlug := settings.AccountSlug(value)
		if msg := a.checkAccountSlug(svc, provider, newSlug, slug); msg != "" {
			a.notice(levelWarning, msg)
			return reopen()
		}
		if newSlug == slug {
			return reopen()
		}
		if err := svc.RenameAccount(provider, slug, newSlug); err != nil {
			a.notice(levelError, accountsPrefix+err.Error())
			return reopen()
		}
		a.rechooseAccount(provider, slug, newSlug)
		a.notice(levelSuccess, "renamed "+slug+" to "+newSlug)
		return reopen()
	})
}

func (a *App) checkAccountSlug(svc Config, provider, slug, ignore string) string {
	if slug == "" {
		return "the account name must hold letters or numbers"
	}
	if slug == ignore {
		return ""
	}
	accounts, err := svc.Accounts(provider)
	if err != nil {
		return ""
	}
	if slices.ContainsFunc(accounts, func(account settings.AccountStatus) bool { return account.Slug == slug }) {
		return "there is already an account named " + slug
	}
	return ""
}

func (a *App) makeDefaultAccount(provider, slug string, reopen func() Cmd) Cmd {
	svc := a.opts.Config
	if err := svc.SetDefaultAccount(provider, slug); err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
		return reopen()
	}
	a.rechooseAccount(provider, slug, "")
	a.notice(levelSuccess, slug+" is now the default account of "+a.providerDisplayLabel(provider))
	return reopen()
}

func (a *App) pickAccount(provider string, account settings.AccountStatus, back func() Cmd) Cmd {
	backendArg := account.Slug
	if account.Default {
		backendArg = ""
	}
	if err := a.useBackendAccount(provider, backendArg); err != nil {
		a.notice(levelError, accountActionPrefix+err.Error())
		return nil
	}
	a.notice(levelSuccess, "using "+a.providerDisplayLabel(provider)+" "+providerAccountLabel(account))
	cmds := []Cmd{a.loadModels(), a.refreshQuota(false, false)}
	if back != nil {
		cmds = append(cmds, back())
	}
	return Batch(cmds...)
}

func (a *App) accountNamed(provider, name string) (settings.AccountStatus, bool) {
	if _, ok := a.knownProviderStatus(provider); !ok {
		a.notice(levelWarning, unknownProviderMsg+provider)
		return settings.AccountStatus{}, false
	}
	accounts, err := a.opts.Config.Accounts(provider)
	if err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
		return settings.AccountStatus{}, false
	}
	account, ok := findAccountByName(accounts, name)
	if !ok {
		a.notice(levelWarning, "no account "+name+" for "+provider)
		return settings.AccountStatus{}, false
	}
	return account, true
}

func (a *App) useAccountNamed(provider, name string) Cmd {
	account, ok := a.accountNamed(provider, name)
	if !ok {
		return nil
	}
	return a.pickAccount(provider, account, nil)
}

func (a *App) defaultAccountCommand(provider, name string) Cmd {
	account, ok := a.accountNamed(provider, name)
	if !ok {
		return nil
	}
	return a.makeDefaultAccount(provider, account.Slug, func() Cmd { return nil })
}

func (a *App) modelAccountAction() Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	model := item.ID
	if !ok || model == autoModelID || model == savedModelsID {
		model = a.modelStatus().Current
	}
	provider, _, paired := pages.SplitModelID(model)
	if !paired {
		a.notice(levelWarning, "pick a model to choose its provider's account")
		return nil
	}
	back := func() Cmd {
		a.openModelSelector()
		return nil
	}
	return a.openProviderAccounts(provider, back)
}

func (a *App) addAccount(provider, name string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(name) == "" {
		a.ask(accountNamePrompt, false, "", func(value string) Cmd {
			return a.startNewAccount(provider, value)
		})
		return nil
	}
	return a.startNewAccount(provider, name)
}

func (a *App) startNewAccount(provider, name string) Cmd {
	svc := a.opts.Config
	slug := settings.AccountSlug(name)
	if msg := a.checkAccountSlug(svc, settings.SignInProvider(provider), slug, ""); msg != "" {
		a.notice(levelWarning, msg)
		return nil
	}
	return a.signInAccount(provider, slug)
}

func (a *App) signInAccount(provider, slug string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	accountProvider := settings.SignInProvider(provider)
	if ways := settings.SignInWays(svc.SignIns(), provider); len(ways) > 0 {
		return a.signInTo(ways, slug)
	}
	if accountProvider == agyProvider {
		return a.agyToken(slug)
	}
	return a.askAPIKey(accountProvider, slug)
}

func (a *App) askAPIKey(provider, slug string) Cmd {
	svc := a.opts.Config
	label := provider
	env := ""
	if status, ok := a.knownProviderStatus(provider); ok {
		label = pages.ProviderLabel(status)
		env = status.EnvVar
	}
	state := askState{
		prompt: label + " API key",
		secret: true,
		onSubmit: func(key string) Cmd {
			return func() Msg {
				if err := svc.LoginAccount(provider, slug, key); err != nil {
					return configResultMsg{level: "error", text: "login: " + err.Error()}
				}
				text := "logged in to " + label
				if slug != "" && slug != settings.DefaultAccount {
					text += " as " + slug
				}
				return configResultMsg{level: "success", text: text, next: a.loadModels}
			}
		},
	}
	if env != "" {
		state.hint = "$" + env
	}
	return a.openAsk(state, "")
}

type cameBackMsg struct{ link, code string }

func signInItems(logins []settings.SignIn) []overlay.DialogItem {
	var items []overlay.DialogItem
	for _, login := range logins {
		provider, _, _ := strings.Cut(login.Name(), "-")
		if slices.ContainsFunc(items, func(item overlay.DialogItem) bool { return item.ID == provider }) {
			continue
		}
		label := login.Label()
		if len(settings.SignInWays(logins, provider)) > 1 {
			label = failover.ProviderLabel(provider)
		}
		items = append(items, overlay.DialogItem{ID: provider, Label: "Sign in: " + label})
	}
	return items
}

func (a *App) signInTo(ways []settings.SignIn, account string) Cmd {
	for i, way := range ways {
		ways[i] = way.For(account)
	}
	if len(ways) == 1 {
		return a.signIn(ways[0])
	}
	items := make([]overlay.DialogItem, len(ways))
	for i, way := range ways {
		items[i] = overlay.DialogItem{ID: way.Name(), Label: way.Label()}
	}
	a.choose("Sign in", items, false, func(item overlay.DialogItem) Cmd {
		for _, way := range ways {
			if way.Name() == item.ID {
				return a.signIn(way)
			}
		}
		return nil
	})
	return nil
}

func (a *App) signIn(login settings.SignIn) Cmd {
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

type signInStartedMsg struct {
	login  settings.SignIn
	link   string
	err    error
	ctx    context.Context
	cancel context.CancelFunc
}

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
	if ask, ok := a.overlay.Top().(*overlay.Ask); ok {
		ask.Opens = true
	}
	page, ok := login.(settings.SelfReturning)
	if !ok {
		return nil
	}
	return func() Msg {
		code, err := page.Wait(ctx)
		if err != nil {
			return nil
		}
		return cameBackMsg{link: link, code: code}
	}
}

func (a *App) cameBack(msg cameBackMsg) Cmd {
	d, ok := a.overlay.Top().(*overlay.Ask)
	if !ok || d.Link != msg.link {
		return nil
	}
	return a.submitAsk(d.ID(), msg.code)
}

func (a *App) signedIn(login settings.SignIn, account string, err error) Msg {
	if err != nil {
		return configResultMsg{level: "error", text: login.Explain(err)}
	}
	if account == "" {
		account = login.Label()
	}
	return configResultMsg{level: "success", text: "Connected as " + account, next: a.loadModels}
}

func (a *App) chooseAccount(login settings.SignIn, choices []settings.AccountChoice) Cmd {
	items := make([]overlay.DialogItem, len(choices))
	for i, choice := range choices {
		items[i] = overlay.DialogItem{ID: strconv.Itoa(i), Label: choice.Label}
	}
	a.choose("Which account?", items, len(items) > 10, func(item overlay.DialogItem) Cmd {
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

type accountArgs struct {
	provider string
	add      bool
	name     string
}

func parseAccountArgs(arg string) accountArgs {
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return accountArgs{}
	}
	args := accountArgs{provider: fields[0]}
	for i := 1; i < len(fields); i++ {
		if fields[i] != "--add" {
			continue
		}
		args.add = true
		if i+1 < len(fields) {
			args.name = fields[i+1]
		}
		break
	}
	return args
}

func (a *App) loginCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	args := parseAccountArgs(arg)
	if args.add {
		return a.addAccount(args.provider, args.name)
	}
	if args.provider != "" {
		return a.loginProvider(args.provider)
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	if logins := svc.SignIns(); len(logins) > 0 {
		items := append(signInItems(logins), overlay.DialogItem{ID: loginAPIKey, Label: "Use an API key"})
		a.choose("Login", items, false, func(item overlay.DialogItem) Cmd {
			if item.ID != loginAPIKey {
				return a.loginProvider(item.ID)
			}
			a.openLoginProviders(statuses)
			return nil
		})
		return nil
	}
	a.openLoginProviders(statuses)
	return nil
}

func (a *App) openLoginProviders(statuses []settings.ProviderStatus) {
	items := make([]overlay.DialogItem, 0, len(statuses)+1)
	for _, status := range statuses {
		if status.Name == agyProvider {
			continue
		}
		items = append(items, overlay.DialogItem{
			ID:     status.Name,
			Label:  pages.ProviderLabel(status),
			Tag:    "[" + status.Name + "]",
			Value:  providerStatusValue(status),
			Doc:    status.Name + " · " + status.EnvVar,
			Search: status.Name + " " + status.Label + " " + status.EnvVar,
		})
	}
	items = append(items, overlay.DialogItem{
		ID:    agyProvider,
		Label: agyProvider,
		Tag:   "[" + agyProvider + "]",
		Value: "paste a token",
		Doc:   "sign in with the antigravity token",
	})
	a.choose("Login", items, true, func(item overlay.DialogItem) Cmd {
		return a.loginProvider(item.ID)
	})
	sel := a.topSelector()
	if sel == nil {
		return
	}
	sel.SetEmpty("no providers to log in to")
}

func (a *App) loginProvider(name string) Cmd {
	return a.signInAccount(name, a.accountReplaceSlug(settings.SignInProvider(name)))
}

func (a *App) accountReplaceSlug(provider string) string {
	if choice := a.accountFor(provider); choice != "" {
		return choice
	}
	return a.defaultAccountSlug(provider)
}

func (a *App) agyToken(account string) Cmd {
	svc := a.opts.Config
	a.ask("paste the "+agyProvider+" token", true, "", func(raw string) Cmd {
		return func() Msg {
			if err := svc.AgySaveToken(raw, account); err != nil {
				return configResultMsg{level: levelError, text: agy.ErrorMessage(err)}
			}
			return configResultMsg{level: levelSuccess, text: "saved the " + agyProvider + " token", next: a.loadModels}
		}
	})
	return nil
}

func (a *App) logoutCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name := strings.TrimSpace(arg); name != "" {
		return a.logoutProvider(name)
	}
	stored, err := svc.StoredProviders()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	items := make([]overlay.DialogItem, 0, len(stored)+1)
	for _, name := range stored {
		items = append(items, overlay.DialogItem{ID: name, Label: name})
	}
	agyListed := svc.AgyIdentity("") != "" || svc.AgyConnected("")
	if !agyListed {
		if accounts, err := svc.Accounts(agyProvider); err == nil && len(accounts) > 0 {
			agyListed = true
		}
	}
	if agyListed {
		items = append(items, overlay.DialogItem{ID: agyProvider, Label: agyProvider})
	}
	if len(items) == 0 {
		a.notice(levelInfo, "nothing to log out")
		return nil
	}
	a.choose("Logout", items, false, func(item overlay.DialogItem) Cmd {
		return a.logoutProvider(item.ID)
	})
	return nil
}

func (a *App) logoutProvider(name string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	return func() Msg {
		if err := svc.Logout(name); err != nil {
			return configResultMsg{level: levelError, text: "logout: " + err.Error()}
		}
		text := "logged out " + name
		if name != agyProvider {
			if statuses, err := svc.Providers(); err == nil {
				for _, status := range statuses {
					if status.Name == name && status.Configured {
						text += "; still configured via " + status.Source
					}
				}
			}
		}
		return configResultMsg{level: levelSuccess, text: text, next: a.loadModels}
	}
}
