package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

const (
	scopedTitle    = "Model Configuration"
	scopedSubtitle = "Session-only. Ctrl+S to save to settings."
	scopedHint     = "enter/space toggle • ctrl+p provider • ctrl+a all • ctrl+x none • ctrl+s save • esc apply to session"
)

type scopedState struct {
	enabled []string
}

func (a *app) scopedModelsCommand() tea.Cmd {
	if a.opts.Config == nil {
		return a.configUnavailable()
	}
	state := &scopedState{enabled: dedupeIDs(a.cycle)}
	a.openScopedSelector(state, "")
	return nil
}

func (a *app) openScopedSelector(state *scopedState, cursorID string) {
	a.chooseKeepID(dialogScoped, scopedTitle, scopedItems(a.modelRows(), state.enabled), true, func(selectorItem) tea.Cmd {
		return nil
	})
	sel := a.selectorByID(dialogScoped)
	if sel == nil {
		return
	}
	sel.SetSubtitle(scopedSubtitle)
	sel.SetHint(scopedHint)
	sel.SetEmpty(a.modelSelectorEmpty())
	sel.SetStatus(scopedStatus(len(dedupeIDs(state.enabled)), len(a.modelRows())))
	a.pick.keys = a.scopedKeys(state)
	if cursorID != "" {
		sel.SetCursorID(cursorID)
	}
}

func (a *app) scopedKeys(state *scopedState) func(tea.KeyPressMsg) (tea.Cmd, bool) {
	return func(msg tea.KeyPressMsg) (tea.Cmd, bool) {
		km := a.keys.Dialog
		switch {
		case key.Matches(msg, km.Select, km.Space):
			a.toggleScoped(state)
			return nil, true
		case key.Matches(msg, km.ToggleProvider):
			a.toggleScopedProvider(state)
			return nil, true
		case key.Matches(msg, km.SelectAll):
			state.enabled = scopedAllIDs(a.modelRows())
			a.refreshScoped(state, "")
			return nil, true
		case key.Matches(msg, km.SelectNone):
			state.enabled = nil
			a.refreshScoped(state, "")
			return nil, true
		case key.Matches(msg, km.MoveUp):
			a.moveScoped(state, -1)
			return nil, true
		case key.Matches(msg, km.MoveDown):
			a.moveScoped(state, 1)
			return nil, true
		case key.Matches(msg, km.Save):
			return a.saveScoped(state), true
		case key.Matches(msg, km.Cancel):
			a.applyScoped(state)
			return nil, true
		}
		return nil, false
	}
}

func (a *app) applyScoped(state *scopedState) {
	a.cycle = dedupeIDs(state.enabled)
	a.cancelDialog()
}

func (a *app) toggleScoped(state *scopedState) {
	sel := a.topSelector()
	if sel == nil {
		return
	}
	item, ok := sel.Selected()
	if !ok {
		return
	}
	if i := slices.Index(state.enabled, item.ID); i >= 0 {
		state.enabled = append(state.enabled[:i], state.enabled[i+1:]...)
	} else {
		state.enabled = append(state.enabled, item.ID)
	}
	a.refreshScoped(state, item.ID)
}

func (a *app) toggleScopedProvider(state *scopedState) {
	sel := a.topSelector()
	if sel == nil {
		return
	}
	item, ok := sel.Selected()
	if !ok {
		return
	}
	row, found := rowByID(a.modelRows(), item.ID)
	if !found || row.Provider == "" {
		a.toggleScoped(state)
		return
	}
	ids := make([]string, 0, len(a.modelRows()))
	for _, other := range a.modelRows() {
		if other.Provider == row.Provider && !other.Unavailable {
			ids = append(ids, other.ID)
		}
	}
	all := true
	for _, id := range ids {
		if !slices.Contains(state.enabled, id) {
			all = false
			break
		}
	}
	if all {
		state.enabled = slices.DeleteFunc(state.enabled, func(id string) bool {
			return slices.Contains(ids, id)
		})
	} else {
		for _, id := range ids {
			if !slices.Contains(state.enabled, id) {
				state.enabled = append(state.enabled, id)
			}
		}
	}
	a.refreshScoped(state, item.ID)
}

func (a *app) moveScoped(state *scopedState, delta int) {
	sel := a.topSelector()
	if sel == nil {
		return
	}
	item, ok := sel.Selected()
	if !ok {
		return
	}
	i := slices.Index(state.enabled, item.ID)
	if i < 0 {
		return
	}
	j := i + delta
	if j < 0 || j >= len(state.enabled) {
		return
	}
	state.enabled[i], state.enabled[j] = state.enabled[j], state.enabled[i]
	a.refreshScoped(state, item.ID)
}

func (a *app) refreshScoped(state *scopedState, cursorID string) {
	sel := a.topSelector()
	if sel == nil {
		return
	}
	if cursorID == "" {
		if item, ok := sel.Selected(); ok {
			cursorID = item.ID
		}
	}
	query := sel.Query()
	rows := a.modelRows()
	sel.SetItemsKeep(scopedItems(rows, state.enabled))
	sel.SetSubtitle(scopedSubtitle)
	sel.SetHint(scopedHint)
	sel.SetEmpty(a.modelSelectorEmpty())
	sel.SetStatus(scopedStatus(len(dedupeIDs(state.enabled)), len(rows)))
	sel.SetQuery(query)
	sel.Refilter()
	if cursorID != "" {
		sel.SetCursorID(cursorID)
	}
	a.pick.keys = a.scopedKeys(state)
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
	a.notice("success", "saved models.cycle")
	return a.commitCmd()
}

func scopedItems(rows []modelRow, enabled []string) []selectorItem {
	items := make([]selectorItem, 0, len(rows)+len(enabled))
	seen := make(map[string]bool, len(rows)+len(enabled))
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		row, ok := rowByID(rows, id)
		if !ok {
			row = modelRow{ID: id}
		}
		items = append(items, selectorItem{
			ID:      row.ID,
			Label:   modelLabel(row),
			Tag:     modelTag(row),
			Doc:     modelDoc(row),
			Current: slices.Contains(enabled, id),
			Search:  row.ID + " " + row.Name + " " + row.Description,
		})
	}
	for _, id := range enabled {
		add(id)
	}
	for _, row := range rows {
		if row.Unavailable {
			continue
		}
		add(row.ID)
	}
	return items
}

func scopedStatus(enabled, total int) string {
	if total == 0 || enabled == 0 || enabled >= total {
		return "all enabled"
	}
	return fmt.Sprintf("%d of %d enabled", enabled, total)
}

func scopedAllIDs(rows []modelRow) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Unavailable {
			continue
		}
		out = append(out, row.ID)
	}
	return dedupeIDs(out)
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
