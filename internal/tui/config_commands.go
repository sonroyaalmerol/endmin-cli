package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

const (
	settingsTitle   = "Settings"
	settingsHint    = "enter/space edit · ctrl+r reset · type to search · esc cancel"
	settingsAskHint = "enter save · esc cancel · empty resets"
)

func (a *app) configUnavailable() tea.Cmd {
	a.notice("warning", "settings are not available")
	return a.commitCmd()
}

func (a *app) settingsCommand() tea.Cmd {
	a.openSettingsList("", "")
	return nil
}

func (a *app) openSettingsList(query, key string) tea.Cmd {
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
		items = append(items, settingItem(entry))
	}
	a.chooseKeepID(dialogSettings, settingsTitle, items, true, func(item selectorItem) tea.Cmd {
		return a.pickSetting(item.ID, a.currentQuery())
	})
	sel := a.selectorByID(dialogSettings)
	if sel == nil {
		return nil
	}
	sel.SetHint(settingsHint)
	sel.SetQuery(query)
	sel.Refilter()
	if key != "" {
		sel.SetCursorID(key)
	}
	a.pick.keys = a.settingsKeys()
	return nil
}

func (a *app) currentQuery() string {
	sel := a.topSelector()
	if sel == nil {
		return ""
	}
	return sel.Query()
}

func (a *app) settingsKeys() func(tea.KeyPressMsg) (tea.Cmd, bool) {
	return func(msg tea.KeyPressMsg) (tea.Cmd, bool) {
		query := a.currentQuery()
		switch {
		case key.Matches(msg, a.keys.Dialog.Space):
			return a.toggleSetting(query), true
		case key.Matches(msg, a.keys.Dialog.Reset):
			return a.resetSetting(query), true
		}
		return nil, false
	}
}

func (a *app) toggleSetting(query string) tea.Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	return a.pickSetting(item.ID, query)
}

func (a *app) resetSetting(query string) tea.Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	entry, ok := a.settingEntry(item.ID)
	if !ok {
		return nil
	}
	return a.submitSetting(entry, "", query, item.ID)
}

func (a *app) pickSetting(key, query string) tea.Cmd {
	entry, ok := a.settingEntry(key)
	if !ok {
		return nil
	}
	if entry.Kind == settings.KindBool || entry.Kind == settings.KindEnum {
		return a.cycleSettingValue(entry, query)
	}
	return a.settingsAsk(entry, query)
}

func (a *app) cycleSettingValue(entry settings.Entry, query string) tea.Cmd {
	values := entry.Enum
	if entry.Kind == settings.KindBool {
		values = []string{"false", "true"}
	}
	if len(values) == 0 {
		return nil
	}
	next := values[0]
	for i, value := range values {
		if value == entry.Value {
			next = values[(i+1)%len(values)]
			break
		}
	}
	warn, err := validateSetting(entry.Key, next, a.modelRows())
	if err != nil {
		a.notice("error", err.Error())
		return tea.Batch(a.commitCmd(), a.openSettingsList(query, entry.Key))
	}
	restart, err := a.storeSetting(entry, next)
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return tea.Batch(a.commitCmd(), a.openSettingsList(query, entry.Key))
	}
	return a.finishSetting(entry, next, warn, restart, query, entry.Key)
}

func (a *app) settingsAsk(entry settings.Entry, query string) tea.Cmd {
	initial := entry.Value
	if entry.Kind == settings.KindList {
		initial = listText(entry.Value)
	}
	return a.openAsk(askState{
		prompt: entry.Key,
		doc:    entry.Doc,
		hint:   settingsAskHint,
		validate: func(value string) error {
			_, err := validateSetting(entry.Key, value, a.modelRows())
			return err
		},
		onSubmit: func(value string) tea.Cmd {
			return a.submitSetting(entry, value, query, entry.Key)
		},
		onCancel: func() tea.Cmd {
			return a.openSettingsList(query, entry.Key)
		},
	}, initial)
}

func (a *app) submitSetting(entry settings.Entry, value, query, key string) tea.Cmd {
	if a.opts.Config == nil {
		return a.configUnavailable()
	}
	warn, err := validateSetting(entry.Key, value, a.modelRows())
	if err != nil {
		return a.reopenSettingsAsk(entry, value, query, key, err.Error())
	}
	restart, err := a.storeSetting(entry, value)
	if err != nil {
		return a.reopenSettingsAsk(entry, value, query, key, "settings: "+err.Error())
	}
	return a.finishSetting(entry, value, warn, restart, query, key)
}

func (a *app) reopenSettingsAsk(entry settings.Entry, value, query, key, message string) tea.Cmd {
	cmd := a.settingsAsk(entry, query)
	if ask, ok := a.overlay.Top().(*dialog.Ask); ok {
		a.ed.setValue(value)
		ask.SetErr(message)
	}
	return cmd
}

func (a *app) storeSetting(entry settings.Entry, value string) (bool, error) {
	svc := a.opts.Config
	value = strings.TrimSpace(value)
	if value == "" {
		return svc.Unset(entry.Key)
	}
	return svc.Set(entry.Key, value)
}

func (a *app) finishSetting(entry settings.Entry, value string, warn string, restart bool, query, key string) tea.Cmd {
	if warn != "" {
		a.notice("warning", warn)
	}
	value = strings.TrimSpace(value)
	text := "reset " + entry.Key
	if value != "" {
		text = "saved " + entry.Key + "=" + value
	}
	if restart {
		a.notice("warning", text+"; restart endmin to apply")
	} else {
		a.notice("success", text)
	}
	if entry.Source == settings.SourceFlag {
		if flag := overrideFlag(entry.Key); flag != "" {
			a.notice("warning", entry.Key+" is set by "+flag+" for this process; the saved value applies next start")
		}
	}
	cmds := []tea.Cmd{a.commitCmd(), a.openSettingsList(query, key)}
	if entry.Key == "driver" || entry.Key == "default.model" {
		cmds = append(cmds, a.loadModels())
	}
	return tea.Batch(cmds...)
}

func (a *app) settingEntry(key string) (settings.Entry, bool) {
	svc := a.opts.Config
	if svc == nil {
		return settings.Entry{}, false
	}
	entries, err := svc.Settings()
	if err != nil {
		return settings.Entry{}, false
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry, true
		}
	}
	return settings.Entry{}, false
}

func settingItem(entry settings.Entry) selectorItem {
	value := entry.Value
	if value == "" {
		value = entry.Default
	}
	if value == "" {
		value = "(empty)"
	}
	tags := make([]string, 0, 2)
	switch entry.Source {
	case settings.SourceFlag:
		tags = append(tags, "flag")
	case settings.SourceDefault:
		tags = append(tags, "default")
	}
	if entry.Apply == settings.ApplyRestart {
		tags = append(tags, "restart")
	}
	doc := entry.Doc
	if entry.Default != "" {
		doc += " (default " + entry.Default + ")"
	}
	return selectorItem{
		ID:     entry.Key,
		Label:  entry.Key,
		Value:  value,
		Tag:    strings.Join(tags, " "),
		Doc:    doc,
		Search: entry.Key + " " + entry.Doc,
	}
}

func validateSetting(key, value string, models []modelRow) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	switch key {
	case "default.model":
		provider, rest, ok := splitModelID(value)
		if !ok || provider == "" || rest == "" {
			return "", errors.New("default.model must be provider/id")
		}
		if len(models) == 0 {
			return "", nil
		}
		if row, ok := rowByID(models, value); ok && !row.Unavailable {
			return "", nil
		}
		return "not in the current model list", nil
	case "default.effort":
		if !slices.Contains(effortLevels, value) {
			return "", fmt.Errorf("default.effort must be one of %s", strings.Join(effortLevels, ", "))
		}
	}
	return "", nil
}

func overrideFlag(key string) string {
	for name, mapped := range settings.StartupMapping() {
		if mapped == key {
			return "--" + name
		}
	}
	return ""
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
		a.notice("warning", text+"; restart endmin to apply")
	} else {
		a.notice("success", text)
	}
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
		items = append(items, selectorItem{ID: name, Label: label})
	}
	a.choose("Driver", items, false, func(item selectorItem) tea.Cmd {
		return a.applyDriver(item.ID)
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
				a.setPrimary(entry.Value)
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
