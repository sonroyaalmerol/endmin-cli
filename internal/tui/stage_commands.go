package tui

import (
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

const (
	stageCustom    = "\x00custom"
	stageAdd       = "add"
	stageRemove    = "remove"
	stageUp        = "up"
	stageDown      = "down"
	stageReset     = "reset"
	stageDone      = "done"
	stageResetAll  = "reset"
	stageKeyFormat = "provider/id"
)

func (a *app) stageModelsCommand(arg string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(arg) == stageResetAll {
		a.choose("Reset all stage models", selectorItemsFromStrings([]string{"yes", "no"}), false, func(item selectorItem) tea.Cmd {
			if item.id != "yes" {
				return nil
			}
			return a.resetAllChains()
		})
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "stage models: "+err.Error())
		return a.commitCmd()
	}
	primary := primaryChain(slots)
	items := make([]selectorItem, 0, len(slots))
	for _, slot := range slots {
		value := effectiveChain(slot, primary, a.model)
		items = append(items, selectorItem{
			id:     slotID(slot),
			label:  slot.Name,
			tag:    "[" + slot.Kind + "]",
			value:  value,
			doc:    slot.Kind + " " + slot.Name,
			search: slot.Kind + " " + slot.Name,
		})
	}
	a.chooseKeep("Stage models", items, false, func(item selectorItem) tea.Cmd {
		for _, slot := range slots {
			if slotID(slot) == item.id {
				return a.openSlotMenu(slot)
			}
		}
		return nil
	})
	return nil
}

func slotID(slot configops.Slot) string {
	return slot.Kind + " " + slot.Name
}

func primaryChain(slots []configops.Slot) []string {
	for _, slot := range slots {
		if slot.Kind == configops.SlotRole && slot.Name == "primary" {
			return slot.List
		}
	}
	return nil
}

func effectiveChain(slot configops.Slot, primary []string, session string) string {
	if slot.Kind == configops.SlotStage && slot.Default && len(primary) > 0 {
		return "inherits primary: " + strings.Join(primary, " → ")
	}
	if len(slot.List) > 0 {
		return strings.Join(slot.List, " → ")
	}
	model := session
	if model == "" {
		model = "none"
	}
	return "uses session model (" + model + ")"
}

func (a *app) openStageMenu(kind, name string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "stage models: "+err.Error())
		return a.commitCmd()
	}
	for _, slot := range slots {
		if slot.Kind == kind && slot.Name == name {
			return a.openSlotMenu(slot)
		}
	}
	a.notice("error", "stage models: "+name+" is gone")
	return a.commitCmd()
}

func (a *app) openSlotMenu(slot configops.Slot) tea.Cmd {
	items := []selectorItem{
		{id: stageAdd, label: "add model"},
		{id: stageRemove, label: "remove model"},
		{id: stageUp, label: "move up"},
		{id: stageDown, label: "move down"},
		{id: stageReset, label: "reset to default"},
		{id: stageDone, label: "done"},
	}
	a.chooseKeep(slotID(slot), items, false, func(item selectorItem) tea.Cmd {
		return a.stageAction(slot, item.id)
	})
	return nil
}

func (a *app) stageAction(slot configops.Slot, action string) tea.Cmd {
	switch action {
	case stageDone:
		a.cancelDialog()
		return nil
	case stageAdd:
		return a.chooseStageAdd(slot)
	case stageRemove, stageUp, stageDown:
		return a.chooseStageEntry(slot, action)
	case stageReset:
		svc := a.opts.Config
		if svc == nil {
			return a.configUnavailable()
		}
		if err := svc.ResetChain(slot.Kind, slot.Name); err != nil {
			a.notice("error", "stage models: "+err.Error())
			return a.commitCmd()
		}
		return a.stageSaved("reset "+slotID(slot), slot.Kind, slot.Name)
	}
	return nil
}

func stageAddItems(rows []modelRow) []selectorItem {
	items := make([]selectorItem, 0, len(rows)+1)
	for _, row := range rows {
		items = append(items, selectorItem{
			id:     row.ID,
			label:  modelLabel(row),
			tag:    modelTag(row),
			doc:    modelDoc(row),
			search: row.ID + " " + row.Name + " " + row.Description,
		})
	}
	items = append(items, selectorItem{id: stageCustom, label: "custom…", doc: "type a provider/id"})
	return items
}

func (a *app) chooseStageAdd(slot configops.Slot) tea.Cmd {
	items := stageAddItems(a.modelRows())
	a.choose("Add to "+slotID(slot), items, true, func(item selectorItem) tea.Cmd {
		if item.id == stageCustom {
			a.ask("model "+stageKeyFormat, false, "", func(value string) tea.Cmd {
				value = strings.TrimSpace(value)
				if !validStageKey(value) {
					return func() tea.Msg {
						return configResultMsg{level: "error", text: "model must be " + stageKeyFormat, next: func() tea.Cmd {
							return a.openStageMenu(slot.Kind, slot.Name)
						}}
					}
				}
				return a.setChainList(slot, appendModel(slot.List, value))
			})
			return nil
		}
		return a.setChainList(slot, appendModel(slot.List, item.id))
	})
	return nil
}

func (a *app) chooseStageEntry(slot configops.Slot, action string) tea.Cmd {
	if len(slot.List) == 0 {
		a.notice("info", slotID(slot)+" has no models")
		return a.commitCmd()
	}
	title := "Move up"
	switch action {
	case stageRemove:
		title = "Remove model"
	case stageDown:
		title = "Move down"
	}
	items := make([]selectorItem, 0, len(slot.List))
	for i, id := range slot.List {
		items = append(items, selectorItem{id: strconv.Itoa(i), label: id})
	}
	a.choose(title, items, false, func(item selectorItem) tea.Cmd {
		index, err := strconv.Atoi(item.id)
		if err != nil || index < 0 || index >= len(slot.List) {
			return nil
		}
		list := append([]string(nil), slot.List...)
		switch action {
		case stageRemove:
			list = append(list[:index], list[index+1:]...)
		case stageUp:
			if index == 0 {
				return nil
			}
			list[index-1], list[index] = list[index], list[index-1]
		case stageDown:
			if index == len(list)-1 {
				return nil
			}
			list[index+1], list[index] = list[index], list[index+1]
		}
		return a.setChainList(slot, list)
	})
	return nil
}

func (a *app) setChainList(slot configops.Slot, list []string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.SetChain(slot.Kind, slot.Name, list); err != nil {
		a.notice("error", "stage models: "+err.Error())
		return a.commitCmd()
	}
	return a.stageSaved("saved "+slotID(slot), slot.Kind, slot.Name)
}

func (a *app) stageSaved(text, kind, name string) tea.Cmd {
	return func() tea.Msg {
		return configResultMsg{level: "success", text: text, next: func() tea.Cmd {
			return a.openStageMenu(kind, name)
		}}
	}
}

func (a *app) resetAllChains() tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.ResetAllChains(); err != nil {
		a.notice("error", "stage models: "+err.Error())
		return a.commitCmd()
	}
	return func() tea.Msg {
		return configResultMsg{level: "success", text: "reset all stage models"}
	}
}

func appendModel(list []string, id string) []string {
	return append(append([]string(nil), list...), id)
}

func validStageKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}
