package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

const (
	agyProvider  = "antigravity"
	loginAccount = "account"
	loginAPIKey  = "api-key"
)

func providerLabel(status configops.ProviderStatus) string {
	if status.Label != "" && status.Label != status.Name {
		return status.Label
	}
	return status.Name
}

func providerSourceText(status configops.ProviderStatus) string {
	if !status.Configured {
		if status.EnvVar != "" {
			return "not configured ($" + status.EnvVar + ")"
		}
		return "not configured"
	}
	switch status.Source {
	case "secret":
		return "stored"
	case "env":
		if status.EnvVar != "" {
			return "env ($" + status.EnvVar + ")"
		}
		return "env"
	case "file":
		return "file"
	}
	return "configured"
}

func providerStatusValue(status configops.ProviderStatus) string {
	if !status.Configured {
		return "• not configured"
	}
	return "✓ " + providerSourceText(status)
}

func (a *app) providersCommand() tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice("error", "providers: "+err.Error())
		return a.commitCmd()
	}
	slices.SortStableFunc(statuses, func(left, right configops.ProviderStatus) int {
		switch {
		case left.Configured == right.Configured:
			return 0
		case left.Configured:
			return -1
		default:
			return 1
		}
	})
	rows := make([]blockRow, 0, len(statuses)+2)
	for _, status := range statuses {
		mark := "•"
		if status.Configured {
			mark = "✓"
		}
		rows = append(rows, blockRow{
			mark:  mark,
			label: providerLabel(status),
			value: providerSourceText(status),
			good:  status.Configured,
		})
	}
	identity := svc.AgyIdentity()
	if identity == "" && svc.AgyConnected() {
		identity = "connected"
	}
	agyMark := "•"
	agyValue := identity
	if agyValue == "" {
		agyValue = "not signed in"
	} else {
		agyMark = "✓"
	}
	rows = append(rows, blockRow{mark: agyMark, label: agyProvider, value: agyValue, good: agyMark == "✓"})
	driver := a.settingValue("driver")
	if driver == "" {
		driver = "default"
	}
	rows = append(rows, blockRow{label: "driver", value: driver})
	styled, plain := renderInfoBlock(a.st, "Providers", rows)
	a.tr.PushNote(plain, styled)
	return a.commitCmd()
}

func (a *app) loginCommand(arg string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name := strings.TrimSpace(arg); name != "" {
		return a.loginProvider(name)
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice("error", "providers: "+err.Error())
		return a.commitCmd()
	}
	if svc.AgyLoginAvailable() {
		items := []selectorItem{
			{ID: loginAccount, Label: "Sign in with an account (antigravity)"},
			{ID: loginAPIKey, Label: "Use an API key"},
		}
		a.choose("Login", items, false, func(item selectorItem) tea.Cmd {
			if item.ID == loginAccount {
				return a.agyLogin()
			}
			a.openLoginProviders(statuses)
			return nil
		})
		return nil
	}
	a.openLoginProviders(statuses)
	return nil
}

func (a *app) openLoginProviders(statuses []configops.ProviderStatus) {
	items := make([]selectorItem, 0, len(statuses)+1)
	for _, status := range statuses {
		if status.Name == agyProvider {
			continue
		}
		items = append(items, selectorItem{
			ID:     status.Name,
			Label:  providerLabel(status),
			Tag:    "[" + status.Name + "]",
			Value:  providerStatusValue(status),
			Doc:    status.Name + " · " + status.EnvVar,
			Search: status.Name + " " + status.Label + " " + status.EnvVar,
		})
	}
	items = append(items, selectorItem{
		ID:    agyProvider,
		Label: agyProvider,
		Tag:   "[" + agyProvider + "]",
		Value: "paste a token",
		Doc:   "sign in with the antigravity token",
	})
	a.choose("Login", items, true, func(item selectorItem) tea.Cmd {
		return a.loginProvider(item.ID)
	})
	sel := a.topSelector()
	if sel == nil {
		return
	}
	sel.SetEmpty("no providers to log in to")
}

func (a *app) loginProvider(name string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name == agyProvider {
		return a.agyLogin()
	}
	label := name
	env := ""
	if statuses, err := svc.Providers(); err == nil {
		for _, status := range statuses {
			if status.Name == name {
				label = providerLabel(status)
				env = status.EnvVar
			}
		}
	}
	state := askState{
		prompt: label + " API key",
		secret: true,
		onSubmit: func(key string) tea.Cmd {
			return func() tea.Msg {
				if err := svc.Login(name, key); err != nil {
					return configResultMsg{level: "error", text: "login: " + err.Error()}
				}
				return configResultMsg{level: "success", text: "logged in to " + label, next: a.loadModels}
			}
		},
	}
	if env != "" {
		state.hint = "$" + env
	}
	return a.openAsk(state, "")
}

func (a *app) agyLogin() tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if !svc.AgyLoginAvailable() {
		a.ask("paste the "+agyProvider+" token", true, "", func(raw string) tea.Cmd {
			return func() tea.Msg {
				if err := svc.AgySaveToken(raw); err != nil {
					return configResultMsg{level: "error", text: configops.AgyErrorMessage(err)}
				}
				return configResultMsg{level: "success", text: "saved the " + agyProvider + " token", next: a.loadModels}
			}
		})
		return nil
	}
	url, err := svc.AgyStart()
	if err != nil {
		a.notice("error", configops.AgyErrorMessage(err))
		return a.commitCmd()
	}
	a.notice("info", "open this URL, then paste the code:\n"+url)
	a.ask("code", false, "", func(code string) tea.Cmd {
		return func() tea.Msg {
			email, err := svc.AgyComplete(a.ctx, code)
			if err != nil {
				return configResultMsg{level: "error", text: configops.AgyErrorMessage(err)}
			}
			return configResultMsg{level: "success", text: "Connected as " + email, next: a.loadModels}
		}
	})
	return a.commitCmd()
}

func (a *app) logoutCommand(arg string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name := strings.TrimSpace(arg); name != "" {
		return a.logoutProvider(name)
	}
	stored, err := svc.StoredProviders()
	if err != nil {
		a.notice("error", "providers: "+err.Error())
		return a.commitCmd()
	}
	items := make([]selectorItem, 0, len(stored)+1)
	for _, name := range stored {
		items = append(items, selectorItem{ID: name, Label: name})
	}
	if svc.AgyIdentity() != "" || svc.AgyConnected() {
		items = append(items, selectorItem{ID: agyProvider, Label: agyProvider})
	}
	if len(items) == 0 {
		a.notice("info", "nothing to log out")
		return a.commitCmd()
	}
	a.choose("Logout", items, false, func(item selectorItem) tea.Cmd {
		return a.logoutProvider(item.ID)
	})
	return nil
}

func (a *app) logoutProvider(name string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	return func() tea.Msg {
		var err error
		if name == agyProvider {
			err = svc.AgyLogout()
		} else {
			err = svc.Logout(name)
		}
		if err != nil {
			return configResultMsg{level: "error", text: "logout: " + err.Error()}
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
		return configResultMsg{level: "success", text: text, next: a.loadModels}
	}
}
