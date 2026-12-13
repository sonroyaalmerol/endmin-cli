package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

const agyProvider = "antigravity"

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
	lines := make([]string, 0, len(statuses)+3)
	for _, status := range statuses {
		mark := "✗"
		if status.Configured {
			mark = "✓"
		}
		line := mark + " " + status.Name
		if status.Label != "" && status.Label != status.Name {
			line += " (" + status.Label + ")"
		}
		if status.Source != "" {
			line += " [" + status.Source + "]"
		} else if status.EnvVar != "" {
			line += " [" + status.EnvVar + " unset]"
		}
		lines = append(lines, line)
	}
	identity := svc.AgyIdentity()
	if identity == "" && svc.AgyConnected() {
		identity = "connected"
	}
	if identity == "" {
		identity = "not signed in"
	}
	lines = append(lines, agyProvider+": "+identity)
	driver := a.settingValue("driver")
	if driver == "" {
		driver = "default"
	}
	lines = append(lines, "driver: "+driver)
	lines = append(lines, "companion: agy companion when driver=api and agy is on PATH")
	a.notice("info", strings.Join(lines, "\n"))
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
	items := []selectorItem{{id: agyProvider, label: agyProvider}}
	for _, status := range statuses {
		items = append(items, selectorItem{id: status.Name, label: status.Name, detail: status.Label})
	}
	a.choose("Login", items, true, func(item selectorItem) tea.Cmd {
		return a.loginProvider(item.id)
	})
	return nil
}

func (a *app) loginProvider(name string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name == agyProvider {
		return a.agyLogin()
	}
	a.ask(name+" api key", true, "", func(key string) tea.Cmd {
		return func() tea.Msg {
			if err := svc.Login(name, key); err != nil {
				return configResultMsg{level: "error", text: "login: " + err.Error()}
			}
			return configResultMsg{level: "success", text: "saved key for " + name, next: a.loadModels}
		}
	})
	return nil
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
		items = append(items, selectorItem{id: name, label: name})
	}
	if svc.AgyIdentity() != "" || svc.AgyConnected() {
		items = append(items, selectorItem{id: agyProvider, label: agyProvider})
	}
	if len(items) == 0 {
		a.notice("info", "nothing to log out")
		return a.commitCmd()
	}
	a.choose("Logout", items, false, func(item selectorItem) tea.Cmd {
		return a.logoutProvider(item.id)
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
