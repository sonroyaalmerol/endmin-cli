package tui

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	scopedTitle    = "Scoped models"
	scopedSubtitle = "primary runs the main thread; each scoped pool feeds the matching worker tool."
	scopedHint     = "enter pick a pool · esc close"
	scopedResetAll = "reset"

	scopedCustom    = "\x00custom"
	scopedAdd       = "add"
	scopedRemove    = "remove"
	scopedUp        = "up"
	scopedDown      = "down"
	scopedReset     = "reset"
	scopedDone      = "done"
	scopedKeyFormat = "provider/id"

	dialogScoped    = "scoped"
	dialogScopedSlot = "scoped-slot"
	dialogScopedAdd = "scoped-add"
)

// scopedLabel is the task-oriented label shown for one scoped pool.
func scopedLabel(r role.Role) string {
	switch r {
	case role.Primary:
		return "Primary (main thread)"
	case role.Scout:
		return "Scout (research)"
	case role.Implementer:
		return "Implementer (write code)"
	case role.Reviewer:
		return "Reviewer (review a change)"
	case role.Compactor:
		return "Compactor (summarize long runs)"
	case role.Classifier:
		return "Classifier (scope check)"
	}
	return r.String()
}

func slotByRole(slots []configops.Slot, r role.Role) (configops.Slot, bool) {
	for _, slot := range slots {
		if slot.Name == r.String() {
			return slot, true
		}
	}
	return configops.Slot{}, false
}

// scopedInherits reports the pool a role falls back to when its own chain is
// empty: classifier cascades through reviewer to primary, the rest to primary.
func scopedInherits(r role.Role) (role.Role, bool) {
	switch r {
	case role.Primary:
		return "", false
	case role.Classifier:
		return role.Reviewer, true
	default:
		return role.Primary, true
	}
}

func scopedEffective(r role.Role, slots []configops.Slot, session string) string {
	if slot, ok := slotByRole(slots, r); ok && len(slot.List) > 0 {
		return strings.Join(slot.List, " → ")
	}
	switch r {
	case role.Primary:
		model := session
		if model == "" {
			model = "none"
		}
		return "falls back to the session model (" + model + ")"
	case role.Classifier:
		if slot, ok := slotByRole(slots, role.Reviewer); ok && len(slot.List) > 0 {
			return "inherits reviewer: " + strings.Join(slot.List, " → ")
		}
	}
	if slot, ok := slotByRole(slots, role.Primary); ok && len(slot.List) > 0 {
		return "inherits primary: " + strings.Join(slot.List, " → ")
	}
	return "inherits primary (unset)"
}

func scopedHintFor(r role.Role) string {
	if parent, ok := scopedInherits(r); ok {
		return "Falls back to the " + parent.String() + " pool when empty."
	}
	return "Runs the main thread; Ctrl+P cycles this pool."
}

// scopedSlots reads the scoped pools from the model config.
func (a *ui) scopedSlots() []configops.Slot {
	svc := a.opts.Config
	if svc == nil {
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		return nil
	}
	return slots
}

// scopedListItems renders one row per canonical scope with its effective chain.
func (a *ui) scopedListItems() []selectorItem {
	return scopedItems(a.scopedSlots(), a.model)
}

func (a *ui) scopedModelsCommand(arg string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(arg) == scopedResetAll {
		a.choose("Reset all scoped models", selectorItemsFromStrings([]string{"yes", "no"}), false, func(item selectorItem) tea.Cmd {
			if item.ID != "yes" {
				return nil
			}
			return a.resetAllChains()
		})
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	a.openScopedList(slots, "")
	return nil
}

func (a *ui) openScopedList(slots []configops.Slot, cursor string) {
	a.scopedName = ""
	a.chooseKeepID(dialogScoped, scopedTitle, scopedItems(slots, a.model), true, func(item selectorItem) tea.Cmd {
		r, ok := role.Parse(item.ID)
		if !ok {
			return nil
		}
		return a.openScopedMenu(r)
	})
	sel := a.selectorByID(dialogScoped)
	if sel == nil {
		return
	}
	sel.SetSubtitle(scopedSubtitle)
	sel.SetHint(scopedHint)
	if cursor != "" {
		sel.SetCursorID(cursor)
	}
}

// returnToScopedList refills the open pool list with the chains on disk.
func (a *ui) returnToScopedList(cursor string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	if sel := a.selectorByID(dialogScoped); sel != nil {
		query := sel.Query()
		sel.SetItemsKeep(scopedItems(slots, a.model))
		sel.SetQuery(query)
		sel.Refilter()
		if cursor != "" {
			sel.SetCursorID(cursor)
		}
		return nil
	}
	a.openScopedList(slots, cursor)
	return nil
}

func scopedItems(slots []configops.Slot, session string) []selectorItem {
	items := make([]selectorItem, 0, len(role.All))
	for _, r := range role.All {
		items = append(items, selectorItem{
			ID:     r.String(),
			Label:  scopedLabel(r),
			Tag:    "[" + r.String() + "]",
			Value:  scopedEffective(r, slots, session),
			Doc:    scopedHintFor(r),
			Search: r.String() + " " + scopedLabel(r),
		})
	}
	return items
}

// scopedSlotRole reports the pool whose menu is currently open.
func (a *ui) scopedSlotRole() (role.Role, bool) {
	if a.scopedName == "" {
		return "", false
	}
	return role.Parse(a.scopedName)
}

// scopedMenuItems lists the actions available for one pool. The pool menu is
// rebuilt whenever the models or the pool change.
func (a *ui) scopedMenuItems(r role.Role) []selectorItem {
	return []selectorItem{
		{ID: scopedAdd, Label: "add model", Doc: "append a model to " + r.String()},
		{ID: scopedRemove, Label: "remove model"},
		{ID: scopedUp, Label: "move up"},
		{ID: scopedDown, Label: "move down"},
		{ID: scopedReset, Label: "reset to the inherited pool"},
		{ID: scopedDone, Label: "done"},
	}
}

func (a *ui) openScopedMenu(r role.Role) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	a.scopedName = r.String()
	items := a.scopedMenuItems(r)
	a.chooseKeepID(dialogScopedSlot, scopedLabel(r), items, false, func(item selectorItem) tea.Cmd {
		return a.scopedAction(r, item.ID)
	})
	sel := a.selectorByID(dialogScopedSlot)
	if sel == nil {
		return nil
	}
	sel.SetSubtitle(scopedEffective(r, slots, a.model))
	sel.SetHint(scopedHintFor(r))
	return nil
}

func (a *ui) scopedAction(r role.Role, action string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	slot, _ := slotByRole(slots, r)
	switch action {
	case scopedDone:
		return a.returnToScopedList(r.String())
	case scopedAdd:
		return a.chooseScopedAdd(r, slot)
	case scopedRemove, scopedUp, scopedDown:
		return a.chooseScopedEntry(r, slot, action)
	case scopedReset:
		if err := svc.ResetChain(r.String()); err != nil {
			a.notice("error", "scoped models: "+err.Error())
			return a.commitCmd()
		}
		return a.scopedSaved("reset "+r.String(), r)
	}
	return nil
}

// scopedCandidates lists the models a pool may hold. Only antigravity pools
// may carry antigravity models, matching modelconfig.Validate.
func (a *ui) scopedCandidates(r role.Role) []modelRow {
	rows := a.modelRows()
	out := make([]modelRow, 0, len(rows))
	for _, row := range rows {
		if modelconfig.IsAntigravity(row.ID) != r.Spec().Antigravity {
			continue
		}
		out = append(out, row)
	}
	return out
}

func scopedAddItems(rows []modelRow) []selectorItem {
	items := make([]selectorItem, 0, len(rows)+1)
	for _, row := range rows {
		items = append(items, selectorItem{
			ID:     row.ID,
			Label:  modelLabel(row),
			Tag:    modelTag(row),
			Doc:    modelDoc(row),
			Search: row.ID + " " + row.Name + " " + row.Description,
		})
	}
	items = append(items, selectorItem{ID: scopedCustom, Label: "custom…", Doc: "type a provider/id"})
	return items
}

func scopedKeyError(r role.Role) string {
	if r.Spec().Antigravity {
		return "model must be " + scopedKeyFormat + " and served by antigravity"
	}
	return "model must be " + scopedKeyFormat + " and must not be an antigravity model"
}

func (a *ui) chooseScopedAdd(r role.Role, slot configops.Slot) tea.Cmd {
	a.scopedName = r.String()
	items := scopedAddItems(a.scopedCandidates(r))
	a.chooseKeepID(dialogScopedAdd, "Add to "+scopedLabel(r), items, true, func(item selectorItem) tea.Cmd {
		if item.ID == scopedCustom {
			a.ask("model "+scopedKeyFormat, false, "", func(value string) tea.Cmd {
				value = strings.TrimSpace(value)
				if !validScopedKey(value) || modelconfig.IsAntigravity(value) != r.Spec().Antigravity {
					return func() tea.Msg {
						return configResultMsg{level: "error", text: scopedKeyError(r), next: func() tea.Cmd {
							return a.openScopedMenu(r)
						}}
					}
				}
				return a.setChainList(r, appendModel(slot.List, value))
			})
			return nil
		}
		return a.setChainList(r, appendModel(slot.List, item.ID))
	})
	return nil
}

func (a *ui) chooseScopedEntry(r role.Role, slot configops.Slot, action string) tea.Cmd {
	if len(slot.List) == 0 {
		a.notice("info", scopedLabel(r)+" has no models")
		return a.commitCmd()
	}
	title := "Move up"
	switch action {
	case scopedRemove:
		title = "Remove model"
	case scopedDown:
		title = "Move down"
	}
	items := make([]selectorItem, 0, len(slot.List))
	for i, id := range slot.List {
		items = append(items, selectorItem{ID: strconv.Itoa(i), Label: id})
	}
	a.scopedName = r.String()
	a.choose(title, items, false, func(item selectorItem) tea.Cmd {
		index, err := strconv.Atoi(item.ID)
		if err != nil || index < 0 || index >= len(slot.List) {
			return nil
		}
		list := append([]string(nil), slot.List...)
		switch action {
		case scopedRemove:
			list = append(list[:index], list[index+1:]...)
		case scopedUp:
			if index == 0 {
				return nil
			}
			list[index-1], list[index] = list[index], list[index-1]
		case scopedDown:
			if index == len(list)-1 {
				return nil
			}
			list[index+1], list[index] = list[index], list[index+1]
		}
		return a.setChainList(r, list)
	})
	return nil
}

func (a *ui) setChainList(r role.Role, list []string) tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.SetChain(r.String(), list); err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	return a.scopedSaved("saved "+r.String(), r)
}

// scopedSaved reports the write and reopens the pool menu so the user can keep
// editing the same chain.
func (a *ui) scopedSaved(text string, r role.Role) tea.Cmd {
	return func() tea.Msg {
		return configResultMsg{level: "success", text: text, next: func() tea.Cmd {
			return a.openScopedMenu(r)
		}}
	}
}

func (a *ui) resetAllChains() tea.Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.ResetAllChains(); err != nil {
		a.notice("error", "scoped models: "+err.Error())
		return a.commitCmd()
	}
	return func() tea.Msg {
		return configResultMsg{level: "success", text: "reset all scoped models"}
	}
}

func appendModel(list []string, id string) []string {
	return append(append([]string(nil), list...), id)
}

func validScopedKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}

// scopedKeys keeps esc working on the pool list and pool menus.
func (a *ui) scopedKeys() func(tea.KeyPressMsg) (tea.Cmd, bool) {
	return func(msg tea.KeyPressMsg) (tea.Cmd, bool) {
		if key.Matches(msg, a.keys.Dialog.Cancel) {
			a.cancelDialog()
			return nil, true
		}
		return nil, false
	}
}
