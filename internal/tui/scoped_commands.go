package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const scopedHint = "enter toggle • ctrl+a all • ctrl+x none • alt+up/down move • ctrl+s save • esc cancel"

type scopedState struct {
	enabled []string
}

func (a *app) scopedModelsCommand() tea.Cmd {
	if a.opts.Config == nil {
		return a.configUnavailable()
	}
	state := &scopedState{enabled: dedupeIDs(a.cycle)}
	a.choose("Scoped models", scopedItems(a.models, state.enabled), false, nil)
	if a.selKind != selDialog || a.dlg == nil {
		return nil
	}
	a.sel.hint = scopedHint
	a.dlg.keys = a.scopedKeys(state)
	return nil
}

func (a *app) scopedKeys(state *scopedState) func(string) (tea.Cmd, bool) {
	return func(key string) (tea.Cmd, bool) {
		switch key {
		case "enter":
			a.toggleScoped(state)
			return nil, true
		case "ctrl+a":
			state.enabled = modelIDs(a.models)
			a.refreshScoped(state, "")
			return nil, true
		case "ctrl+x":
			state.enabled = nil
			a.refreshScoped(state, "")
			return nil, true
		case "alt+up":
			a.moveScoped(state, -1)
			return nil, true
		case "alt+down":
			a.moveScoped(state, 1)
			return nil, true
		case "ctrl+s":
			return a.saveScoped(state), true
		}
		return nil, false
	}
}

func (a *app) toggleScoped(state *scopedState) {
	item, ok := a.sel.selected()
	if !ok {
		return
	}
	if i := slices.Index(state.enabled, item.id); i >= 0 {
		state.enabled = append(state.enabled[:i], state.enabled[i+1:]...)
	} else {
		state.enabled = append(state.enabled, item.id)
	}
	a.refreshScoped(state, item.id)
}

func (a *app) moveScoped(state *scopedState, delta int) {
	item, ok := a.sel.selected()
	if !ok {
		return
	}
	i := slices.Index(state.enabled, item.id)
	if i < 0 {
		return
	}
	j := i + delta
	if j < 0 || j >= len(state.enabled) {
		return
	}
	state.enabled[i], state.enabled[j] = state.enabled[j], state.enabled[i]
	a.refreshScoped(state, item.id)
}

func (a *app) refreshScoped(state *scopedState, cursorID string) {
	if a.sel == nil {
		return
	}
	if cursorID == "" {
		if item, ok := a.sel.selected(); ok {
			cursorID = item.id
		}
	}
	sel := newSelector("Scoped models", scopedItems(a.models, state.enabled), false)
	sel.hint = scopedHint
	if cursorID != "" {
		sel.setCursorID(cursorID)
	}
	a.sel = sel
	a.selKind = selDialog
}

func (a *app) saveScoped(state *scopedState) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	ids := dedupeIDs(state.enabled)
	var err error
	if len(ids) == 0 {
		_, err = svc.Unset("models.cycle")
	} else {
		_, err = svc.Set("models.cycle", strings.Join(ids, ","))
	}
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return a.commitCmd()
	}
	a.cycle = ids
	a.cancelDialog()
	a.notice("success", "saved the scoped models")
	return a.commitCmd()
}

func scopedItems(models []core.Model, enabled []string) []selectorItem {
	items := make([]selectorItem, 0, len(models)+len(enabled))
	seen := make(map[string]bool, len(models)+len(enabled))
	for _, id := range enabled {
		if seen[id] {
			continue
		}
		seen[id] = true
		items = append(items, selectorItem{id: id, label: "[x] " + id})
	}
	for _, model := range models {
		if seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		items = append(items, selectorItem{id: model.ID, label: "[ ] " + model.ID, detail: model.Name})
	}
	return items
}

func dedupeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func modelIDs(models []core.Model) []string {
	out := make([]string, 0, len(models))
	for _, model := range models {
		out = append(out, model.ID)
	}
	return dedupeIDs(out)
}
