package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func (a *App) configUnavailable() Cmd {
	a.notice(levelWarning, "settings are not available")
	return nil
}

func validateSetting(key, value string, models []modelRow) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	switch key {
	case "default.effort":
		if !slices.Contains(spec.AgyEfforts, value) {
			return "", fmt.Errorf("default.effort must be one of %s", strings.Join(spec.AgyEfforts, ", "))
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

func (a *App) settingValue(key string) string {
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

func (a *App) reloadCommand() Cmd {
	a.models = nil
	a.rows = nil
	cmds := []Cmd{a.loadModels()}
	if svc := a.opts.Config; svc != nil {
		entries, err := svc.Settings()
		if err != nil {
			a.notice(levelError, "reload: "+err.Error())
			return nil
		}
		for _, entry := range entries {
			switch entry.Key {
			case "default.effort":
				a.effort = entry.Value
			case "tui.mouse":
				a.setMouse(entry.Value != "off")
			}
		}
		if primary := a.primaryModel(); primary != "" {
			a.model = primary
		}
		if a.run == nil && a.workflowPick == "" {
			a.resetWorkflow()
		}
	}
	a.notice("info", "reloaded")
	return Batch(cmds...)
}

const (
	agyProvider        = "antigravity"
	loginAPIKey        = "api-key"
	providersPrefix    = "providers: "
	scopedModelsPrefix = "scoped models: "
)

func providerLabel(status settings.ProviderStatus) string {
	if status.Label != "" && status.Label != status.Name {
		return status.Label
	}
	return status.Name
}

func providerSourceText(status settings.ProviderStatus) string {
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

func providerStatusValue(status settings.ProviderStatus) string {
	if !status.Configured {
		return "• not configured"
	}
	return "✓ " + providerSourceText(status)
}

func sortProviderStatuses(statuses []settings.ProviderStatus) {
	slices.SortStableFunc(statuses, func(left, right settings.ProviderStatus) int {
		switch {
		case left.Configured == right.Configured:
			return 0
		case left.Configured:
			return -1
		default:
			return 1
		}
	})
}

func (a *App) providersCommand() Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	sortProviderStatuses(statuses)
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
		if status.Name == agyProvider {
			continue
		}
		if accounts, err := svc.Accounts(status.Name); err == nil && len(accounts) > 1 {
			rows = append(rows, blockRow{
				mark:  " ",
				label: "",
				value: "account: " + accountListText(accounts),
				good:  status.Configured,
			})
		}
	}
	agyAccounts, agyErr := svc.Accounts(agyProvider)
	if agyErr == nil && len(agyAccounts) > 0 {
		for _, account := range agyAccounts {
			value := account.Slug
			if account.Default {
				value += " (default)"
			}
			if account.Name != "" {
				value += " · " + account.Name
			}
			mark := "•"
			if account.Connected {
				mark = "✓"
			} else {
				value += " · not connected"
			}
			rows = append(rows, blockRow{mark: mark, label: agyProvider, value: value, good: account.Connected})
		}
	} else {
		identity := svc.AgyIdentity("")
		if identity == "" && svc.AgyConnected("") {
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
	}
	a.tr.PushTable("Providers", rows)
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
		items := append(signInItems(logins), DialogItem{ID: loginAPIKey, Label: "Use an API key"})
		a.choose("Login", items, false, func(item DialogItem) Cmd {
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
	items := make([]DialogItem, 0, len(statuses)+1)
	for _, status := range statuses {
		if status.Name == agyProvider {
			continue
		}
		items = append(items, DialogItem{
			ID:     status.Name,
			Label:  providerLabel(status),
			Tag:    "[" + status.Name + "]",
			Value:  providerStatusValue(status),
			Doc:    status.Name + " · " + status.EnvVar,
			Search: status.Name + " " + status.Label + " " + status.EnvVar,
		})
	}
	items = append(items, DialogItem{
		ID:    agyProvider,
		Label: agyProvider,
		Tag:   "[" + agyProvider + "]",
		Value: "paste a token",
		Doc:   "sign in with the antigravity token",
	})
	a.choose("Login", items, true, func(item DialogItem) Cmd {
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

// agyToken takes agy's own token where signing in does not work.
func (a *App) agyToken(account string) Cmd {
	svc := a.opts.Config
	a.ask("paste the "+agyProvider+" token", true, "", func(raw string) Cmd {
		return func() Msg {
			if err := svc.AgySaveToken(raw, account); err != nil {
				return configResultMsg{level: levelError, text: settings.AgyErrorMessage(err)}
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
	items := make([]DialogItem, 0, len(stored)+1)
	for _, name := range stored {
		items = append(items, DialogItem{ID: name, Label: name})
	}
	agyListed := svc.AgyIdentity("") != "" || svc.AgyConnected("")
	if !agyListed {
		if accounts, err := svc.Accounts(agyProvider); err == nil && len(accounts) > 0 {
			agyListed = true
		}
	}
	if agyListed {
		items = append(items, DialogItem{ID: agyProvider, Label: agyProvider})
	}
	if len(items) == 0 {
		a.notice("info", "nothing to log out")
		return nil
	}
	a.choose("Logout", items, false, func(item DialogItem) Cmd {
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

	dialogScoped     = "scoped"
	dialogScopedSlot = "scoped-slot"
	dialogScopedAdd  = "scoped-add"
)

func slotByRole(slots []settings.ConfigSlot, r spec.Role) (settings.ConfigSlot, bool) {
	for _, slot := range slots {
		if slot.Name == r.String() {
			return slot, true
		}
	}
	return settings.ConfigSlot{}, false
}

func scopedEffective(r spec.Role, slots []settings.ConfigSlot, session string) string {
	if slot, ok := slotByRole(slots, r); ok && len(slot.List) > 0 {
		return strings.Join(slot.List, " → ")
	}
	if r == spec.Primary {
		if session == "" {
			session = "none"
		}
		return "falls back to the session model (" + session + ")"
	}
	for parent := r.Spec().Inherits; parent != ""; parent = parent.Spec().Inherits {
		if slot, found := slotByRole(slots, parent); found && len(slot.List) > 0 {
			return "inherits " + parent.String() + ": " + strings.Join(slot.List, " → ")
		}
	}
	return "inherits primary (unset)"
}

func scopedHintFor(r spec.Role) string {
	about := r.Spec()
	if about.Inherits == "" {
		return about.Hint + " Ctrl+P cycles this pool."
	}
	return about.Hint + " Falls back to the " + about.Inherits.String() + " pool when empty."
}

// scopedSlots reads the scoped pools from the model config.
func (a *App) scopedSlots() []settings.ConfigSlot {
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
func (a *App) scopedListItems() []DialogItem {
	return scopedItems(a.scopedSlots(), a.model)
}

func (a *App) scopedModelsCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(arg) == scopedResetAll {
		a.choose("Reset all scoped models", DialogItemsFromStrings([]string{"yes", "no"}), false, func(item DialogItem) Cmd {
			if item.ID != "yes" {
				return nil
			}
			return a.resetAllChains()
		})
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	a.openScopedList(slots, "")
	return nil
}

func (a *App) openScopedList(slots []settings.ConfigSlot, cursor string) {
	a.scopedName = ""
	a.chooseKeepID(dialogScoped, scopedTitle, scopedItems(slots, a.model), true, func(item DialogItem) Cmd {
		r, ok := spec.ParseRole(item.ID)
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
func (a *App) returnToScopedList(cursor string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	if sel := a.selectorByID(dialogScoped); sel != nil {
		query := sel.Query()
		sel.SetItemsKeep(scopedItems(slots, a.model))
		sel.SetQuery(query)
		if cursor != "" {
			sel.SetCursorID(cursor)
		}
		return nil
	}
	a.openScopedList(slots, cursor)
	return nil
}

func scopedItems(slots []settings.ConfigSlot, session string) []DialogItem {
	items := make([]DialogItem, 0, len(spec.AllRoles))
	for _, r := range spec.AllRoles {
		items = append(items, DialogItem{
			ID:     r.String(),
			Label:  r.Spec().Label,
			Value:  scopedEffective(r, slots, session),
			Doc:    scopedHintFor(r),
			Search: r.String() + " " + r.Spec().Label,
		})
	}
	return items
}

// scopedSlotRole reports the pool whose menu is currently open.
func (a *App) scopedSlotRole() (spec.Role, bool) {
	if a.scopedName == "" {
		return "", false
	}
	return spec.ParseRole(a.scopedName)
}

// scopedMenuItems lists the actions available for one pool. The pool menu is
// rebuilt whenever the models or the pool change.
func (a *App) scopedMenuItems(r spec.Role) []DialogItem {
	return []DialogItem{
		{ID: scopedAdd, Label: "add model", Doc: "append a model to " + r.String()},
		{ID: scopedRemove, Label: "remove model"},
		{ID: scopedUp, Label: "move up"},
		{ID: scopedDown, Label: "move down"},
		{ID: scopedReset, Label: "reset to the inherited pool"},
		{ID: scopedDone, Label: "done"},
	}
}

func (a *App) openScopedMenu(r spec.Role) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	a.scopedName = r.String()
	items := a.scopedMenuItems(r)
	a.chooseKeepID(dialogScopedSlot, r.Spec().Label, items, false, func(item DialogItem) Cmd {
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

func (a *App) scopedAction(r spec.Role, action string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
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
			a.notice(levelError, scopedModelsPrefix+err.Error())
			return nil
		}
		return a.scopedSaved("reset "+r.String(), r)
	}
	return nil
}

// scopedCandidates lists the models a pool may hold. Only antigravity pools
// may carry antigravity models, matching modelconfig.Validate.
func (a *App) scopedCandidates(r spec.Role) []modelRow {
	rows := a.modelRows()
	out := make([]modelRow, 0, len(rows))
	for _, row := range rows {
		// A role that may use agy models takes every model; one that may not
		// takes every other.
		if !scopedAllows(r, row.ID) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// scopedAddItems lists the models a pool may take. Those in it already are
// marked, and for the classifier the decision models, which suit it best,
// come first.
func scopedAddItems(rows []modelRow, r spec.Role, pool []string, efforts map[string][]string) []DialogItem {
	held := make(map[string][]string, len(pool))
	for _, key := range pool {
		base, effort := listedEffort(efforts, key)
		held[base] = append(held[base], effort)
	}
	items := make([]DialogItem, 0, len(rows)+1)
	for _, row := range rows {
		item := DialogItem{
			ID:     row.ID,
			Label:  modelLabel(row),
			Tag:    modelTag(row),
			Doc:    modelDoc(row),
			Search: row.ID + " " + row.Name + " " + row.Description + " " + modelKind(row.ID),
		}
		switch levels, ok := held[row.ID]; {
		case ok:
			item.Current, item.Value = true, withEffort("in pool", strings.Join(slices.DeleteFunc(levels, func(l string) bool { return l == "" }), ", "))
		case r == spec.Classifier && !writes(row.ID):
			item.Value = "recommended"
		}
		items = append(items, item)
	}
	if r == spec.Classifier {
		slices.SortStableFunc(items, func(a, b DialogItem) int {
			return boolOrder(!writes(b.ID), !writes(a.ID))
		})
	}
	items = append(items, DialogItem{ID: scopedCustom, Label: "custom…", Doc: "type a provider/id"})
	return items
}

// scopedAllows says whether the role may use the model.
// scopedAllows matches spec.ModelConfig.Validate: agy models only where the
// role allows them, decision models only for the classifier.
func scopedAllows(r spec.Role, key string) bool {
	if !writes(key) && r != spec.Classifier {
		return false
	}
	return r.Spec().Antigravity || !spec.IsAntigravity(key)
}

func scopedKeyError(r spec.Role, key string) string {
	switch {
	case !writes(key) && r != spec.Classifier:
		return key + " is a decision model, which writes no text: only the classifier can use it"
	case !r.Spec().Antigravity && spec.IsAntigravity(key):
		return "the " + r.String() + " cannot use antigravity models"
	}
	return "model must be " + scopedKeyFormat
}

func (a *App) chooseScopedAdd(r spec.Role, slot settings.ConfigSlot) Cmd {
	a.scopedName = r.String()
	items := scopedAddItems(a.scopedCandidates(r), r, slot.List, a.efforts)
	a.chooseKeepID(dialogScopedAdd, "Add to "+r.Spec().Label, items, true, func(item DialogItem) Cmd {
		if item.ID == scopedCustom {
			a.ask("model "+scopedKeyFormat, false, "", func(value string) Cmd {
				value = strings.TrimSpace(value)
				if !validScopedKey(value) || !scopedAllows(r, value) {
					return func() Msg {
						return configResultMsg{level: levelError, text: scopedKeyError(r, value), next: func() Cmd {
							return a.openScopedMenu(r)
						}}
					}
				}
				return a.setChainList(r, appendModel(slot.List, value))
			})
			return nil
		}
		if levels := a.efforts[item.ID]; len(levels) > 0 {
			return a.chooseScopedEffort(r, slot, item.ID, levels)
		}
		return a.setChainList(r, appendModel(slot.List, item.ID))
	})
	return nil
}

// scopedEffortDefault keeps the session's effort for a model added to a pool.
const scopedEffortDefault = "session"

// chooseScopedEffort asks at what effort a pool runs a model that has levels,
// since agy runs each level as a model of its own: medium adds
// antigravity/gemini-4-neon-medium.
func (a *App) chooseScopedEffort(r spec.Role, slot settings.ConfigSlot, id string, levels []string) Cmd {
	items := make([]DialogItem, 0, len(levels)+1)
	items = append(items, DialogItem{ID: scopedEffortDefault, Label: "session effort", Doc: "follow the effort set with /effort"})
	for _, level := range levels {
		items = append(items, DialogItem{ID: level, Label: level})
	}
	a.choose("Effort for "+modelLabel(modelRow{ID: id}), items, false, func(item DialogItem) Cmd {
		key := id
		if item.ID != scopedEffortDefault {
			key += "-" + item.ID
		}
		return a.setChainList(r, appendModel(slot.List, key))
	})
	return nil
}

func (a *App) chooseScopedEntry(r spec.Role, slot settings.ConfigSlot, action string) Cmd {
	if len(slot.List) == 0 {
		a.notice("info", r.Spec().Label+" has no models")
		return nil
	}
	title := "Move up"
	switch action {
	case scopedRemove:
		title = "Remove model"
	case scopedDown:
		title = "Move down"
	}
	items := make([]DialogItem, 0, len(slot.List))
	for i, id := range slot.List {
		items = append(items, DialogItem{ID: strconv.Itoa(i), Label: id})
	}
	a.scopedName = r.String()
	a.choose(title, items, false, func(item DialogItem) Cmd {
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

func (a *App) setChainList(r spec.Role, list []string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.SetChain(r.String(), list); err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	return a.scopedSaved("saved "+r.String(), r)
}

// scopedSaved reports the write and reopens the pool menu so the user can keep
// editing the same chain.
func (a *App) scopedSaved(text string, r spec.Role) Cmd {
	return func() Msg {
		return configResultMsg{level: levelSuccess, text: text, next: func() Cmd {
			return a.openScopedMenu(r)
		}}
	}
}

func (a *App) resetAllChains() Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.ResetAllChains(); err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	return func() Msg {
		return configResultMsg{level: levelSuccess, text: "reset all scoped models"}
	}
}

// appendModel adds id to a pool, once.
func appendModel(list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	return append(append([]string(nil), list...), id)
}

// boolOrder sorts true before false.
func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func validScopedKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}
