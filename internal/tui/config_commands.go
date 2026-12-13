package tui

import (
	"encoding/json"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const settingReset = "\x00reset"

func (a *app) configUnavailable() tea.Cmd {
	a.notice("warning", "settings are not available")
	return a.commitCmd()
}

func (a *app) settingsCommand() tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	entries, err := svc.Settings()
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return a.commitCmd()
	}
	items := make([]selectorItem, 0, len(entries))
	for _, entry := range entries {
		items = append(items, selectorItem{id: entry.Key, label: entry.Key, detail: settingDetail(entry)})
	}
	a.choose("Settings", items, true, func(item selectorItem) tea.Cmd {
		for _, entry := range entries {
			if entry.Key == item.id {
				return a.editSetting(entry)
			}
		}
		return nil
	})
	return nil
}

func settingDetail(entry settings.Entry) string {
	value := entry.Value
	if value == "" {
		value = "(empty)"
	}
	detail := value + " (" + entry.Source.String() + ")"
	if entry.Apply == settings.ApplyRestart {
		detail += " • restart"
	}
	return detail
}

func (a *app) editSetting(entry settings.Entry) tea.Cmd {
	switch entry.Kind {
	case settings.KindEnum:
		return a.chooseSettingValue(entry, entry.Enum)
	case settings.KindBool:
		return a.chooseSettingValue(entry, []string{"true", "false"})
	}
	initial := entry.Value
	if entry.Kind == settings.KindList {
		initial = listText(entry.Value)
	}
	a.ask(entry.Key, false, initial, func(value string) tea.Cmd {
		return a.saveSetting(entry.Key, value)
	})
	return nil
}

func (a *app) chooseSettingValue(entry settings.Entry, values []string) tea.Cmd {
	items := make([]selectorItem, 0, len(values)+1)
	for _, value := range values {
		label := value
		if value == entry.Value {
			label = "✓ " + value
		}
		items = append(items, selectorItem{id: value, label: label})
	}
	items = append(items, selectorItem{id: settingReset, label: "reset to default"})
	a.choose(entry.Key, items, false, func(item selectorItem) tea.Cmd {
		if item.id == settingReset {
			return a.saveSetting(entry.Key, "")
		}
		return a.saveSetting(entry.Key, item.id)
	})
	return nil
}

func listText(raw string) string {
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return raw
	}
	return strings.Join(items, ",")
}

func (a *app) saveSetting(key, value string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	value = strings.TrimSpace(value)
	if value == "" {
		restart, err := svc.Unset(key)
		return a.settingResult(key, "", restart, err)
	}
	restart, err := svc.Set(key, value)
	return a.settingResult(key, value, restart, err)
}

func (a *app) settingResult(key, value string, restart bool, err error) tea.Cmd {
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return a.commitCmd()
	}
	text := "reset " + key
	if value != "" {
		text = "saved " + key + "=" + value
	}
	if restart {
		text += "; restart endmin to apply"
	}
	a.notice("success", text)
	cmds := []tea.Cmd{a.commitCmd()}
	if key == "driver" || key == "default.model" {
		cmds = append(cmds, a.loadModels())
	}
	return tea.Batch(cmds...)
}

func (a *app) settingValue(key string) string {
	svc := a.opts.Config
	if svc == nil {
		return ""
	}
	entries, err := svc.Settings()
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry.Value
		}
	}
	return ""
}

func driverChoices() []string {
	def, ok := settings.Lookup("driver")
	if !ok || len(def.Enum) == 0 {
		return []string{"agy", "acp", "api"}
	}
	return append([]string(nil), def.Enum...)
}

func (a *app) driverCommand(arg string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name := strings.TrimSpace(arg); name != "" {
		return a.applyDriver(name)
	}
	current := a.settingValue("driver")
	choices := driverChoices()
	items := make([]selectorItem, 0, len(choices))
	for _, name := range choices {
		label := name
		if name == current {
			label = "✓ " + name
		}
		items = append(items, selectorItem{id: name, label: label})
	}
	a.choose("Driver", items, false, func(item selectorItem) tea.Cmd {
		return a.applyDriver(item.id)
	})
	return nil
}

func (a *app) applyDriver(name string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	choices := driverChoices()
	if !slices.Contains(choices, name) {
		a.notice("error", "driver: unknown "+name+"; use "+strings.Join(choices, ", "))
		return a.commitCmd()
	}
	restart, err := svc.Set("driver", name)
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return a.commitCmd()
	}
	notice := a.settingResult("driver", name, restart, nil)
	switch name {
	case "acp":
		a.ask("driver command", false, a.settingValue("driver.command"), func(value string) tea.Cmd {
			return a.saveSetting("driver.command", value)
		})
	case "agy":
		a.ask("agy path", false, a.settingValue("agy.path"), func(value string) tea.Cmd {
			return a.saveSetting("agy.path", value)
		})
	}
	return notice
}

func (a *app) reloadCommand() tea.Cmd {
	a.models = nil
	a.rows = nil
	cmds := []tea.Cmd{a.loadModels()}
	if svc := a.opts.Config; svc != nil {
		entries, err := svc.Settings()
		if err != nil {
			a.notice("error", "reload: "+err.Error())
			return a.commitCmd()
		}
		for _, entry := range entries {
			switch entry.Key {
			case "default.model":
				a.model = entry.Value
			case "default.effort":
				a.effort = entry.Value
			case "models.cycle":
				a.cycle = listItems(entry.Value)
			}
		}
	}
	a.notice("info", "reloaded; driver changes need a restart")
	cmds = append(cmds, a.commitCmd())
	return tea.Batch(cmds...)
}

func listItems(raw string) []string {
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	return items
}
