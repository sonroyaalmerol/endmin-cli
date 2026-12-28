package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/scoped"
)

const (
	modelsTimeout      = 15 * time.Second
	modelSelectorTitle = "Model for this conversation"
	autoModelID        = "auto"
	savedModelsID      = "\x00saved"
)

const (
	scopedTitle    = "Models"
	scopedSubtitle = "Saved for every conversation. Each part tries its models from the top and moves on when one fails; an empty one uses the models of the part it names."
	scopedResetAll = "reset"

	dialogScoped     = "scoped"
	dialogScopedSlot = "scoped-slot"
	dialogScopedAdd  = "scoped-add"

	modelsSuffix = " models"
)

// modelEfforts maps each model the backend lists with effort levels to them.
func modelEfforts(models []core.Model) map[string][]string {
	efforts := map[string][]string{}
	for _, model := range models {
		if len(model.Efforts) > 0 {
			efforts[model.ID] = model.Efforts
		}
	}
	return efforts
}

func mergeModels(backend []core.Model, catalog []settings.ConfigModel, pin string) []modelrow.Row {
	rows := make([]modelrow.Row, 0, len(backend)+len(catalog)+1)
	seen := make(map[string]bool, len(backend)+len(catalog)+1)
	add := func(id, name, description, provider string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		prefix, _, paired := pages.SplitModelID(id)
		switch {
		case paired:
			if provider == "" {
				provider = prefix
			}
		default:
			return
		}
		seen[id] = true
		if name == id {
			name = ""
		}
		rows = append(rows, modelrow.Row{ID: id, Provider: provider, Name: name, Description: description})
	}
	for _, model := range backend {
		add(model.ID, model.Name, model.Description, "")
	}
	sorted := append([]settings.ConfigModel(nil), catalog...)
	slices.SortFunc(sorted, func(a, b settings.ConfigModel) int {
		if order := strings.Compare(a.Provider, b.Provider); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, model := range sorted {
		add(model.ID, model.Name, model.Description, model.Provider)
	}
	pin = strings.TrimSpace(pin)
	if base, _ := modelrow.ListedEffort(modelEfforts(backend), pin); pin != "" && !seen[base] {
		if provider, _, paired := pages.SplitModelID(pin); paired {
			rows = append(rows, modelrow.Row{ID: pin, Provider: provider, Unavailable: true})
		}
	}
	return rows
}

func rowsToModels(rows []modelrow.Row) []core.Model {
	out := make([]core.Model, 0, len(rows))
	for _, row := range rows {
		if row.Unavailable {
			continue
		}
		out = append(out, core.Model{ID: row.ID, Name: row.Name, Description: row.Description})
	}
	return out
}

func (a *App) modelRows() []modelrow.Row {
	if len(a.rows) > 0 {
		return a.rows
	}
	out := make([]modelrow.Row, 0, len(a.models))
	for _, model := range a.models {
		row := modelrow.Row{ID: model.ID, Name: model.Name, Description: model.Description}
		if provider, _, ok := pages.SplitModelID(model.ID); ok {
			row.Provider = provider
		}
		out = append(out, row)
	}
	return out
}

// leadChain is the pool role uses: its own, or the nearest one it falls
// back to. It is empty when the settings store is unavailable, so callers
// fall back to the session model.
func (a *App) leadChain(role spec.Role) []string {
	svc := a.opts.Config
	if svc == nil {
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		return nil
	}
	for ; role != ""; role = role.Spec().Inherits {
		if slot, ok := scoped.SlotByRole(slots, role); ok && len(slot.List) > 0 {
			return slot.List
		}
	}
	return nil
}

// homeModel is the head of home's pool: the model a conversation starts on
// when nothing is pinned.
func (a *App) homeModel() string {
	if list := a.leadChain(spec.Home); len(list) > 0 {
		return list[0]
	}
	return ""
}

// leaderName is what leads the conversation in front, as the user reads it.
func (a *App) leaderName() string {
	return cmp.Or(a.modelStatus().Leader, scoped.RoleName(a.leadRole()))
}

func (a *App) modelSelectorSubtitle() string {
	leader := a.leaderName()
	return "Switches the " + leader + " model of this conversation only. Ctrl+S saves it as the first " + leader + " model for every conversation."
}

// modelSelectorItems are the models the conversation can switch to, by
// provider, after the choice to follow the saved ones.
func (a *App) modelSelectorItems() []overlay.DialogItem {
	rows := slices.Clone(a.modelRows())
	slices.SortStableFunc(rows, func(x, y modelrow.Row) int { return strings.Compare(x.Provider, y.Provider) })
	pool := a.leadChain(a.leadRole())
	saved := make(map[string]string, len(pool))
	for i, key := range pool {
		base, effort := modelrow.ListedEffort(a.efforts, key)
		if _, ok := saved[base]; !ok {
			saved[base] = modelrow.WithEffort("saved "+ordinal(i+1), effort)
		}
	}
	status := a.modelStatus()
	pinned, _ := modelrow.ListedEffort(a.efforts, status.Pinned)
	accountLabels := map[string]string{}
	items := make([]overlay.DialogItem, 0, len(rows)+2)
	if len(rows) == 0 {
		return items
	}
	items = append(items, overlay.DialogItem{
		ID:     savedModelsID,
		Label:  "Edit saved models…",
		Value:  "home, workflows and workers",
		Doc:    "Choose the models each part uses in every conversation, in the order they are tried.",
		Search: "saved models pools roles home orchestrator workers edit",
	})
	leader := a.leaderName()
	auto := overlay.DialogItem{
		ID:      autoModelID,
		Label:   "Follow the saved " + leader + modelsSuffix,
		Doc:     "Use the saved " + leader + " models, each tried in turn.",
		Current: status.Pinned == "",
		Search:  "auto saved default " + leader,
	}
	if len(pool) > 0 {
		auto.Value = scoped.ShortPool(pool, a.efforts)
	}
	items = append(items, auto)
	provider := ""
	for _, row := range rows {
		// The main thread needs a model that writes.
		if !modelrow.Writes(row.ID) {
			continue
		}
		item := overlay.DialogItem{
			ID:      row.ID,
			Label:   modelrow.Label(row),
			Tag:     modelrow.Tag(row),
			Doc:     modelrow.Doc(row),
			Current: row.ID == pinned,
			Value:   saved[row.ID],
			Search:  row.ID + " " + row.Name + " " + row.Description,
		}
		if row.Provider != provider {
			provider = row.Provider
			item.Group = provider
		}
		label, cached := accountLabels[row.Provider]
		if !cached {
			label = a.modelAccountLabel(row.Provider)
			accountLabels[row.Provider] = label
		}
		if label != "" {
			if item.Value != "" {
				item.Value += " · "
			}
			item.Value += "account " + label
		}
		items = append(items, item)
	}
	return items
}

func ordinal(n int) string {
	switch n {
	case 1:
		return "1st"
	case 2:
		return "2nd"
	case 3:
		return "3rd"
	}
	return strconv.Itoa(n) + "th"
}

func (a *App) modelAccountLabel(provider string) string {
	svc := a.opts.Config
	if svc == nil {
		return ""
	}
	accounts, err := svc.Accounts(provider)
	if err != nil || len(accounts) <= 1 {
		return ""
	}
	if choice := a.accountFor(provider); choice != "" {
		return choice
	}
	if slug := defaultSlugOf(accounts); slug != "" {
		return slug
	}
	return accounts[0].Slug
}

func modelSelectorGuidance() string {
	return "no models — /login a provider"
}

func (a *App) modelSelectorEmpty() string {
	if a.modelsLoading {
		return "loading models…"
	}
	if a.modelsErr == nil {
		if len(a.modelRows()) == 0 {
			return modelSelectorGuidance()
		}
		return ""
	}
	if errors.Is(a.modelsErr, core.ErrNoPrimaryModel) {
		return modelSelectorGuidance()
	}
	return modelSelectorGuidance() + "\n" + a.modelsErr.Error()
}

func (a *App) loadModels() Cmd {
	a.modelsGen++
	gen := a.modelsGen
	a.modelsLoading = true
	a.modelsErr = nil
	a.refreshOpenModelLists()
	backend := a.opts.Backend
	svc := a.opts.Config
	pin := strings.TrimSpace(a.homeModel())
	if pin == "" {
		pin = a.modelStatus().Current
	}
	ctx := a.ctx
	return func() Msg {
		loadCtx, cancel := context.WithTimeout(ctx, modelsTimeout)
		defer cancel()
		var (
			backendModels []core.Model
			backendErr    error
			catalog       []settings.ConfigModel
			catalogErr    error
			wg            sync.WaitGroup
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if backend != nil {
				backendModels, backendErr = backend.Models(loadCtx)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if svc != nil {
				catalog, catalogErr = svc.Catalog(loadCtx)
			}
		}()
		wg.Wait()
		rows := mergeModels(backendModels, catalog, pin)
		joined := errors.Join(backendErr, catalogErr)
		if len(rows) > 0 {
			joined = nil
		}
		return modelsMsg{gen: gen, rows: rows, efforts: modelEfforts(backendModels), err: joined}
	}
}

func (a *App) refreshOpenModelLists() {
	if sel := a.selectorByID(dialogModel); sel != nil {
		sel.SetItemsKeep(a.modelSelectorItems())
		sel.SetEmpty(a.modelSelectorEmpty())
		return
	}
	if sel := a.selectorByID(dialogScoped); sel != nil {
		query := sel.Query()
		sel.SetItemsKeep(a.scopedListItems())
		sel.SetQuery(query)
		return
	}
	r, ok := a.scopedSlotRole()
	if !ok {
		return
	}
	if sel := a.selectorByID(dialogScopedSlot); sel != nil {
		slot, _ := scoped.SlotByRole(a.scopedSlots(), r)
		sel.SetItemsKeep(scoped.PoolItems(r, slot.List, a.efforts))
		return
	}
	if sel := a.selectorByID(dialogScopedAdd); sel != nil {
		slot, _ := scoped.SlotByRole(a.scopedSlots(), r)
		sel.SetItemsKeep(scoped.AddItems(a.scopedCandidates(r), r, slot.List, a.efforts))
	}
}

type modelsMsg struct {
	gen     int
	rows    []modelrow.Row
	efforts map[string][]string
	err     error
}

// draftModels are the choices for a run not started yet. A run that ends
// hands its own back, so that the next one starts where it left off.
type draftModels struct {
	pin, effort string
	// model is what a run was last on, when the settings name none.
	model string
}

func (a *App) modelStatus() core.ModelStatus {
	if a.run != nil {
		return a.activity().Models
	}
	status := core.ModelStatus{Pinned: a.draft.pin, Effort: a.draft.effort, Role: spec.Home.String(), Leader: spec.Home.Spec().Label}
	status.Lead = cmp.Or(status.Pinned, a.homeModel(), a.draft.model)
	status.Current = status.Lead
	if status.Effort == "" {
		status.Effort = a.settingValue("default.effort")
	}
	if a.opts.Backend != nil {
		status.Accounts = a.opts.Backend.Accounts()
	}
	return status
}

type quotaMsg struct {
	key      string
	quota    []core.Quota
	err      error
	explicit bool
}

func (a *App) quotaModels() []string {
	status := a.modelStatus()
	models := make([]string, 0, 2)
	for _, model := range []string{cmp.Or(status.Current, status.Lead), status.Worker} {
		if model != "" && !slices.Contains(models, model) {
			models = append(models, model)
		}
	}
	return models
}

func (a *App) refreshQuota(due, explicit bool) Cmd {
	return a.askQuota(due, explicit, explicit)
}

func (a *App) askQuota(due, fresh, explicit bool) Cmd {
	models := a.quotaModels()
	key := strings.Join(models, ",")
	seen := make([]string, 0, 2)
	for _, model := range models {
		provider, _, ok := pages.SplitModelID(model)
		if !ok || slices.Contains(seen, provider) {
			continue
		}
		seen = append(seen, provider)
		if choice := a.accountFor(provider); choice != "" {
			key += "|" + provider + "=" + choice
		}
	}
	if key == a.quotaKey && !due && !explicit {
		return nil
	}
	a.quotaKey = key
	if len(models) == 0 || a.opts.Backend == nil {
		if explicit {
			a.notice("info", "no model selected yet")
		}
		return nil
	}
	backend, ctx := a.opts.Backend, a.ctx
	return func() Msg {
		quota, err := backend.Quota(ctx, models, fresh)
		return quotaMsg{key: key, quota: quota, err: err, explicit: explicit}
	}
}

func (a *App) applyQuota(msg quotaMsg) {
	if msg.key == a.quotaKey {
		a.quota = msg.quota
		a.warnQuota(time.Now())
	}
	if !msg.explicit {
		return
	}
	switch {
	case msg.err != nil:
		a.notice("warning", "usage: "+msg.err.Error())
	case len(msg.quota) == 0:
		a.notice("info", "usage: these models' providers report no plan quota")
	}
}

var quotaWarnLevels = []int{75, 90, 100}

func (a *App) warnQuota(now time.Time) {
	if a.quotaWarned == nil {
		a.quotaWarned = map[string]int{}
	}
	seen := map[string]bool{}
	for _, quota := range a.quota {
		for _, bucket := range quota.Buckets {
			key := quota.Group + "\x00" + bucket.Window
			if seen[key] {
				continue
			}
			seen[key] = true
			used := pages.Used(bucket)
			level := 0
			for _, threshold := range quotaWarnLevels {
				if used >= threshold {
					level = threshold
				}
			}
			if level <= a.quotaWarned[key] {
				a.quotaWarned[key] = level
				continue
			}
			a.quotaWarned[key] = level
			a.notice(quotaNoticeLevel(level), quotaWarning(quota, bucket, used, now))
		}
	}
}

func quotaNoticeLevel(level int) string {
	if level >= 100 {
		return "error"
	}
	return pages.LevelWarning
}

func quotaWarning(quota core.Quota, bucket agent.QuotaBucket, used int, now time.Time) string {
	window := bucket.Window
	if short, ok := quotaWindowLabels[window]; ok && short != "wk" && short != "mo" {
		window = short
	}
	pool := quotaPool(quota.Group)
	text := fmt.Sprintf("Approaching the %s usage limit for %s (%d%% used)", window, pool, used)
	if used >= 100 {
		text = fmt.Sprintf("%s usage limit reached for %s", strings.ToUpper(window[:1])+window[1:], pool)
	}
	if !bucket.Reset.IsZero() {
		text += " · resets " + pages.ResetTime(bucket.Reset, now)
	}
	return text
}

func quotaPool(group string) string {
	provider, pool, _ := strings.Cut(group, "/")
	label := failover.ProviderLabel(provider)
	if pool == "" || strings.EqualFold(pool, provider) || strings.EqualFold(pool, label) {
		return label
	}
	return label + " " + pool
}

var quotaWindowLabels = map[string]string{"session": "5h", "weekly": "wk", "monthly": "mo"}

// leadRole is the role leading what is in front: home before a run starts.
func (a *App) leadRole() spec.Role {
	if r, ok := spec.ParseRole(a.modelStatus().Role); ok {
		return r
	}
	return spec.Home
}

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

func (a *App) scopedListItems() []overlay.DialogItem {
	return scoped.Items(a.scopedSlots(), a.modelStatus().Current, a.efforts)
}

func (a *App) scopedModelsCommand(arg string, back func() Cmd) Cmd {
	a.scopedReturn = back
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(arg) == scopedResetAll {
		a.choose("Reset all scoped models", overlay.DialogItemsFromStrings([]string{"yes", "no"}), false, func(item overlay.DialogItem) Cmd {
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
	a.chooseKeepID(dialogScoped, scopedTitle, scoped.Items(slots, a.modelStatus().Current, a.efforts), true, func(item overlay.DialogItem) Cmd {
		r, ok := spec.ParseRole(item.ID)
		if !ok {
			return nil
		}
		return a.openScopedMenu(r, "")
	})
	a.pick.onClose = a.scopedReturn
	sel := a.selectorByID(dialogScoped)
	if sel == nil {
		return
	}
	sel.SetSubtitle(scopedSubtitle)
	if cursor != "" {
		sel.SetCursorID(cursor)
	}
}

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
		sel.SetItemsKeep(scoped.Items(slots, a.modelStatus().Current, a.efforts))
		sel.SetQuery(query)
		if cursor != "" {
			sel.SetCursorID(cursor)
		}
		return nil
	}
	a.openScopedList(slots, cursor)
	return nil
}

func (a *App) scopedSlotRole() (spec.Role, bool) {
	if a.scopedName == "" {
		return "", false
	}
	return spec.ParseRole(a.scopedName)
}

func (a *App) openScopedMenu(r spec.Role, cursor string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	slot, _ := scoped.SlotByRole(slots, r)
	session := a.modelStatus().Current
	a.chooseKeepID(dialogScopedSlot, scoped.RoleName(r)+modelsSuffix, scoped.PoolItems(r, slot.List, a.efforts), false, func(item overlay.DialogItem) Cmd {
		if index, ok := scoped.EntryIndex(item.ID, slot.List); ok {
			return a.chooseScopedEntryAction(r, slot.List, index)
		}
		return a.scopedAction(r, item.ID)
	})
	a.scopedName = r.String()
	a.pick.keys = a.scopedPoolKeys(r)
	a.pick.onClose = func() Cmd { return a.returnToScopedList(r.String()) }
	sel := a.selectorByID(dialogScopedSlot)
	if sel == nil {
		return nil
	}
	sel.SetSubtitle(scoped.PoolSubtitle(r, slots, session, a.efforts))
	sel.SetCursorID(cursor)
	return nil
}

func (a *App) scopedPoolKeys(r spec.Role) []pickKey {
	entry := func(action string) func() Cmd {
		return func() Cmd { return a.scopedEntryKey(r, action) }
	}
	return []pickKey{
		{key: "ctrl+a", label: "add", do: func() Cmd { return a.scopedAction(r, scoped.Add) }},
		{key: "ctrl+e", label: "effort", do: entry(scoped.Effort)},
		{key: "ctrl+x", label: "remove", do: entry(scoped.Remove)},
		{key: "alt+up", label: "raise", do: entry(scoped.Up)},
		{key: "alt+down", label: "lower", do: entry(scoped.Down)},
	}
}

func (a *App) scopedEntryKey(r spec.Role, action string) Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	slot, _ := scoped.SlotByRole(a.scopedSlots(), r)
	index, ok := scoped.EntryIndex(item.ID, slot.List)
	if !ok {
		return nil
	}
	return a.changeScopedEntry(r, slot.List, index, action)
}

func (a *App) chooseScopedEntryAction(r spec.Role, list []string, index int) Cmd {
	base, effort := modelrow.ListedEffort(a.efforts, list[index])
	items := []overlay.DialogItem{{ID: scoped.Effort, Label: "Change effort", Value: effort}}
	if index > 0 {
		items = append(items, overlay.DialogItem{ID: scoped.Up, Label: "Move up", Doc: "Try it before " + modelrow.Label(modelrow.Row{ID: list[index-1]}) + "."})
	}
	if index < len(list)-1 {
		items = append(items, overlay.DialogItem{ID: scoped.Down, Label: "Move down", Doc: "Try it after " + modelrow.Label(modelrow.Row{ID: list[index+1]}) + "."})
	}
	items = append(items, overlay.DialogItem{ID: scoped.Remove, Label: "Remove"})
	a.choose(base, items, false, func(item overlay.DialogItem) Cmd {
		return a.changeScopedEntry(r, list, index, item.ID)
	})
	a.scopedBack(r, scoped.Entry+strconv.Itoa(index))
	return nil
}

func (a *App) scopedBack(r spec.Role, cursor string) {
	a.scopedName = r.String()
	a.pick.onClose = func() Cmd { return a.openScopedMenu(r, cursor) }
}

func (a *App) changeScopedEntry(r spec.Role, list []string, index int, action string) Cmd {
	list = slices.Clone(list)
	at := index
	switch action {
	case scoped.Effort:
		return a.setScopedEffort(r, list, index)
	case scoped.Remove:
		list = slices.Delete(list, index, index+1)
		at = min(index, len(list)-1)
	case scoped.Up:
		if index == 0 {
			return nil
		}
		list[index-1], list[index] = list[index], list[index-1]
		at--
	case scoped.Down:
		if index == len(list)-1 {
			return nil
		}
		list[index+1], list[index] = list[index], list[index+1]
		at++
	default:
		return nil
	}
	return a.setChainList(r, list, at)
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
	slot, _ := scoped.SlotByRole(slots, r)
	switch action {
	case scoped.Add:
		return a.chooseScopedAdd(r, slot)
	case scoped.Copy:
		return a.chooseScopedCopy(r, slots)
	case scoped.Reset:
		if err := svc.ResetChain(r.String()); err != nil {
			a.notice(levelError, scopedModelsPrefix+err.Error())
			return nil
		}
		return a.scopedSaved("cleared the "+scoped.RoleName(r)+modelsSuffix, r, scoped.Add)
	}
	return nil
}

func (a *App) chooseScopedCopy(r spec.Role, slots []settings.ConfigSlot) Cmd {
	var items []overlay.DialogItem
	var scope spec.Scope
	for _, other := range spec.AllRoles {
		slot, ok := scoped.SlotByRole(slots, other)
		if other == r || !ok || len(slot.List) == 0 {
			continue
		}
		item := overlay.DialogItem{ID: other.String(), Label: scoped.RoleName(other), Value: scoped.ShortPool(slot.List, a.efforts), Doc: scoped.PoolText(slot.List, a.efforts)}
		if other.Spec().Scope != scope {
			scope = other.Spec().Scope
			item.Group = string(scope)
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		a.notice(levelInfo, "no other part has models of its own yet")
		return nil
	}
	a.choose("Copy whose models to "+scoped.RoleName(r)+"?", items, false, func(item overlay.DialogItem) Cmd {
		from, ok := spec.ParseRole(item.ID)
		if !ok {
			return nil
		}
		slot, _ := scoped.SlotByRole(slots, from)
		var list []string
		for _, key := range slot.List {
			if scoped.Allows(r, key) {
				list = append(list, key)
			}
		}
		if len(list) == 0 {
			a.notice(levelWarning, "none of the "+scoped.RoleName(from)+" models can be used for "+scoped.RoleName(r))
			return nil
		}
		if err := a.opts.Config.SetChain(r.String(), list); err != nil {
			a.notice(levelError, scopedModelsPrefix+err.Error())
			return nil
		}
		return a.scopedSaved(scoped.RoleName(r)+" now uses the "+scoped.RoleName(from)+modelsSuffix, r, scoped.Entry+"0")
	})
	a.scopedBack(r, scoped.Copy)
	return nil
}

func (a *App) scopedCandidates(r spec.Role) []modelrow.Row {
	rows := a.modelRows()
	out := make([]modelrow.Row, 0, len(rows))
	for _, row := range rows {
		if !scoped.Allows(r, row.ID) {
			continue
		}
		out = append(out, row)
	}
	return out
}

func (a *App) chooseScopedAdd(r spec.Role, slot settings.ConfigSlot) Cmd {
	items := scoped.AddItems(a.scopedCandidates(r), r, slot.List, a.efforts)
	added := func(list []string) Cmd { return a.setChainList(r, list, len(list)-1) }
	a.chooseKeepID(dialogScopedAdd, "Add to "+scoped.RoleName(r), items, true, func(item overlay.DialogItem) Cmd {
		if item.ID == scoped.Custom {
			a.ask("model "+scoped.KeyFormat, false, "", func(value string) Cmd {
				value = strings.TrimSpace(value)
				if !scoped.ValidKey(value) || !scoped.Allows(r, value) {
					return func() Msg {
						return configResultMsg{level: levelError, text: scoped.KeyError(r, value), next: func() Cmd {
							return a.openScopedMenu(r, scoped.Add)
						}}
					}
				}
				return added(scoped.AppendModel(slot.List, value))
			})
			return nil
		}
		if !modelrow.Writes(item.ID) {
			return added(scoped.AppendModel(slot.List, item.ID))
		}
		return a.chooseScopedEffort(r, item.ID, "", func(key string) Cmd {
			return added(scoped.AppendModel(slot.List, key))
		})
	})
	a.scopedBack(r, scoped.Add)
	return nil
}

const scopedEffortDefault = "\x00default"

var effortDocs = map[string]string{
	"none":   "No thinking, or as little as the model allows.",
	"low":    "Quick answers with little thinking.",
	"medium": "A balance of speed and depth.",
	"high":   "Thinks harder before it answers.",
	"xhigh":  "Thinks longer still, for hard problems.",
	"max":    "As much thinking as the model allows.",
}

func (a *App) chooseScopedEffort(r spec.Role, base, current string, onPick func(key string) Cmd) Cmd {
	levels := a.efforts[base]
	if len(levels) == 0 {
		levels = spec.Efforts
	}
	standard := overlay.DialogItem{ID: scopedEffortDefault, Label: "model default", Doc: "Send no effort: the model thinks as it does by default."}
	if r.Spec().Leads {
		standard = overlay.DialogItem{ID: scopedEffortDefault, Label: "session effort", Doc: "Follow the effort set with /effort."}
	}
	standard.Current = current == ""
	items := append(make([]overlay.DialogItem, 0, len(levels)+1), standard)
	for _, level := range levels {
		items = append(items, overlay.DialogItem{ID: level, Label: level, Doc: effortDocs[level], Current: level == current})
	}
	a.choose("Effort for "+modelrow.Label(modelrow.Row{ID: base}), items, false, func(item overlay.DialogItem) Cmd {
		if item.ID == scopedEffortDefault {
			return onPick(base)
		}
		return onPick(spec.WithEffort(base, item.ID))
	})
	if sel := a.selectorByID(dialogChoose); sel != nil {
		sel.SetCursorID(cmp.Or(current, scopedEffortDefault))
	}
	a.scopedBack(r, scoped.Add)
	return nil
}

func (a *App) setScopedEffort(r spec.Role, list []string, index int) Cmd {
	base, effort := modelrow.ListedEffort(a.efforts, list[index])
	cmd := a.chooseScopedEffort(r, base, effort, func(key string) Cmd {
		if at := slices.Index(list, key); at >= 0 && at != index {
			return a.setChainList(r, slices.Delete(list, index, index+1), min(at, len(list)-2))
		}
		list[index] = key
		return a.setChainList(r, list, index)
	})
	a.scopedBack(r, scoped.Entry+strconv.Itoa(index))
	return cmd
}

func (a *App) setChainList(r spec.Role, list []string, at int) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.SetChain(r.String(), list); err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	cursor := scoped.Entry + strconv.Itoa(at)
	if len(list) == 0 {
		cursor = scoped.Add
	}
	return a.scopedSaved("saved the "+scoped.RoleName(r)+modelsSuffix, r, cursor)
}

func (a *App) scopedSaved(text string, r spec.Role, cursor string) Cmd {
	return func() Msg {
		return configResultMsg{level: levelSuccess, text: text, next: func() Cmd {
			return a.openScopedMenu(r, cursor)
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
