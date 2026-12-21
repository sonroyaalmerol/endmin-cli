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
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
)

const (
	modelsTimeout      = 15 * time.Second
	modelSelectorTitle = "Model for this conversation"
	autoModelID        = "auto"
	savedModelsID      = "\x00saved"
)

type modelRow struct {
	ID          string
	Provider    string
	Name        string
	Description string
	Unavailable bool
}

// listedEffort splits the effort off a pool entry: zai/glm-5.4:high, or an
// effort variant of a listed model, as agy names them, where
// antigravity/gemini-4-neon-medium is antigravity/gemini-4-neon at medium. A
// key that is listed itself, or names no listed effort, comes back whole.
func listedEffort(efforts map[string][]string, key string) (string, string) {
	if base, effort := spec.SplitEffort(key); effort != "" {
		return base, effort
	}
	if _, ok := efforts[key]; ok {
		return key, ""
	}
	base, effort := spec.SplitAgyEffort(key)
	if effort != "" && slices.Contains(efforts[base], effort) {
		return base, effort
	}
	return key, ""
}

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

func mergeModels(backend []core.Model, catalog []settings.ConfigModel, pin string) []modelRow {
	rows := make([]modelRow, 0, len(backend)+len(catalog)+1)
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
		rows = append(rows, modelRow{ID: id, Provider: provider, Name: name, Description: description})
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
	if base, _ := listedEffort(modelEfforts(backend), pin); pin != "" && !seen[base] {
		if provider, _, paired := pages.SplitModelID(pin); paired {
			rows = append(rows, modelRow{ID: pin, Provider: provider, Unavailable: true})
		}
	}
	return rows
}

func rowsToModels(rows []modelRow) []core.Model {
	out := make([]core.Model, 0, len(rows))
	for _, row := range rows {
		if row.Unavailable {
			continue
		}
		out = append(out, core.Model{ID: row.ID, Name: row.Name, Description: row.Description})
	}
	return out
}

func (a *App) modelRows() []modelRow {
	if len(a.rows) > 0 {
		return a.rows
	}
	out := make([]modelRow, 0, len(a.models))
	for _, model := range a.models {
		row := modelRow{ID: model.ID, Name: model.Name, Description: model.Description}
		if provider, _, ok := pages.SplitModelID(model.ID); ok {
			row.Provider = provider
		}
		out = append(out, row)
	}
	return out
}

func modelLabel(row modelRow) string {
	if _, rest, ok := pages.SplitModelID(row.ID); ok {
		return rest
	}
	return row.ID
}

// The kinds of model, beside those that chat.
const (
	kindDecision = "decision"
	kindAgent    = "agent"

	decisionDoc = "Decision model: answers the classifier's questions with probabilities and writes no text, so it can only be the classifier."
	agentDoc    = "Agent: runs its own tools and requests, through its own login."
)

// modelKind says what a model is when it is not one that chats.
func modelKind(id string) string {
	switch {
	case spec.IsDecisionModel(id):
		return kindDecision
	case spec.IsAntigravity(id):
		return kindAgent
	}
	return ""
}

// writes says whether a model can hold a conversation, which every role but
// the classifier needs.
func writes(id string) bool { return !spec.IsDecisionModel(id) }

func modelTag(row modelRow) string {
	if row.Unavailable {
		return "[unavailable]"
	}
	if row.Provider == "" {
		return ""
	}
	if kind := modelKind(row.ID); kind != "" {
		return "[" + row.Provider + " · " + kind + "]"
	}
	return "[" + row.Provider + "]"
}

func modelDoc(row modelRow) string {
	parts := make([]string, 0, 4)
	if row.Unavailable {
		parts = append(parts, "Not in the current model list.")
	}
	if row.Name != "" {
		parts = append(parts, row.Name+".")
	}
	if row.Description != "" && row.Description != row.Name {
		parts = append(parts, strings.TrimSuffix(row.Description, ".")+".")
	}
	switch modelKind(row.ID) {
	case kindDecision:
		parts = append(parts, decisionDoc)
	case kindAgent:
		parts = append(parts, agentDoc)
	}
	return strings.Join(parts, " ")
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
		if slot, ok := slotByRole(slots, role); ok && len(slot.List) > 0 {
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
	return cmp.Or(a.modelStatus().Leader, roleName(a.leadRole()))
}

func (a *App) modelSelectorSubtitle() string {
	leader := a.leaderName()
	return "Switches the " + leader + " model of this conversation only. Ctrl+S saves it as the first " + leader + " model for every conversation."
}

// modelSelectorItems are the models the conversation can switch to, by
// provider, after the choice to follow the saved ones.
func (a *App) modelSelectorItems() []overlay.DialogItem {
	rows := slices.Clone(a.modelRows())
	slices.SortStableFunc(rows, func(x, y modelRow) int { return strings.Compare(x.Provider, y.Provider) })
	pool := a.leadChain(a.leadRole())
	saved := make(map[string]string, len(pool))
	for i, key := range pool {
		base, effort := listedEffort(a.efforts, key)
		if _, ok := saved[base]; !ok {
			saved[base] = withEffort("saved "+ordinal(i+1), effort)
		}
	}
	status := a.modelStatus()
	pinned, _ := listedEffort(a.efforts, status.Pinned)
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
		Label:   "Follow the saved " + leader + " models",
		Doc:     "Use the saved " + leader + " models, each tried in turn.",
		Current: status.Pinned == "",
		Search:  "auto saved default " + leader,
	}
	if len(pool) > 0 {
		auto.Value = shortPool(pool, a.efforts)
	}
	items = append(items, auto)
	provider := ""
	for _, row := range rows {
		// The main thread needs a model that writes.
		if !writes(row.ID) {
			continue
		}
		item := overlay.DialogItem{
			ID:      row.ID,
			Label:   modelLabel(row),
			Tag:     modelTag(row),
			Doc:     modelDoc(row),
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

// withEffort adds the effort a model key carries to a label.
func withEffort(label, effort string) string {
	if effort == "" {
		return label
	}
	return label + " · " + effort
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
		slot, _ := slotByRole(a.scopedSlots(), r)
		sel.SetItemsKeep(scopedPoolItems(r, slot.List, a.efforts))
		return
	}
	if sel := a.selectorByID(dialogScopedAdd); sel != nil {
		slot, _ := slotByRole(a.scopedSlots(), r)
		sel.SetItemsKeep(scopedAddItems(a.scopedCandidates(r), r, slot.List, a.efforts))
	}
}

type modelsMsg struct {
	gen     int
	rows    []modelRow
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
	for _, model := range []string{cmp.Or(status.Lead, status.Current), status.Worker} {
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
