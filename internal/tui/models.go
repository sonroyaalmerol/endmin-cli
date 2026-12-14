package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	modelsTimeout      = 15 * time.Second
	agyDriverName      = "agy"
	modelSelectorHint  = "Enter to select · Ctrl+S to set as default · Esc to cancel"
	modelSelectorTitle = "Model"
	autoModelID        = "auto"
	autoModelLabel     = "auto (primary model)"
	autoModelDoc       = "follow the configured primary model pool"
)

type modelRow struct {
	ID          string
	Provider    string
	Name        string
	Description string
	Unavailable bool
}

func splitModelID(id string) (string, string, bool) {
	provider, rest, ok := strings.Cut(id, "/")
	if !ok || provider == "" || rest == "" {
		return "", "", false
	}
	return provider, rest, true
}

func mergeModels(backend []core.Model, catalog []configops.Model, pin, driver string) []modelRow {
	rows := make([]modelRow, 0, len(backend)+len(catalog)+1)
	seen := make(map[string]bool, len(backend)+len(catalog)+1)
	add := func(id, name, description, provider string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		prefix, _, paired := splitModelID(id)
		switch {
		case paired:
			if provider == "" {
				provider = prefix
			}
		case driver == agyDriverName:
			provider = ""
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
	sorted := append([]configops.Model(nil), catalog...)
	slices.SortFunc(sorted, func(a, b configops.Model) int {
		if order := strings.Compare(a.Provider, b.Provider); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, model := range sorted {
		add(model.ID, model.Name, model.Description, model.Provider)
	}
	pin = strings.TrimSpace(pin)
	if pin != "" && !seen[pin] {
		if provider, _, paired := splitModelID(pin); paired {
			rows = append(rows, modelRow{ID: pin, Provider: provider, Unavailable: true})
		} else if driver == agyDriverName {
			rows = append(rows, modelRow{ID: pin, Unavailable: true})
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

func (a *ui) modelRows() []modelRow {
	if len(a.rows) > 0 {
		return a.rows
	}
	out := make([]modelRow, 0, len(a.models))
	for _, model := range a.models {
		row := modelRow{ID: model.ID, Name: model.Name, Description: model.Description}
		if provider, _, ok := splitModelID(model.ID); ok {
			row.Provider = provider
		}
		out = append(out, row)
	}
	return out
}

func modelLabel(row modelRow) string {
	if _, rest, ok := splitModelID(row.ID); ok {
		return rest
	}
	return row.ID
}

func modelTag(row modelRow) string {
	if row.Unavailable {
		return "[unavailable]"
	}
	if row.Provider == "" {
		return ""
	}
	return "[" + row.Provider + "]"
}

func modelDoc(row modelRow) string {
	parts := make([]string, 0, 3)
	if row.Unavailable {
		parts = append(parts, "not in the current model list")
	}
	if row.Name != "" {
		parts = append(parts, "Model Name: "+row.Name)
	}
	if row.Description != "" {
		parts = append(parts, row.Description)
	}
	return strings.Join(parts, " ")
}

func rowByID(rows []modelRow, id string) (modelRow, bool) {
	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}
	return modelRow{}, false
}

// primaryChain is the configured primary pool. It is empty when the settings
// store is unavailable, so callers fall back to the session model.
func (a *ui) primaryChain() []string {
	svc := a.opts.Config
	if svc == nil {
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		return nil
	}
	slot, ok := slotByRole(slots, role.Primary)
	if !ok {
		return nil
	}
	return slot.List
}

// primaryModel is the head of the primary pool: the model the main thread
// starts on when nothing is pinned.
func (a *ui) primaryModel() string {
	if list := a.primaryChain(); len(list) > 0 {
		return list[0]
	}
	return ""
}

func (a *ui) modelSelectorItems() []selectorItem {
	rows := a.modelRows()
	saved := strings.TrimSpace(a.primaryModel())
	items := make([]selectorItem, 0, len(rows)+1)
	if len(rows) > 0 {
		items = append(items, selectorItem{
			ID:      autoModelID,
			Label:   autoModelLabel,
			Doc:     autoModelDoc,
			Current: a.pinned == "",
			Search:  autoModelLabel + " " + autoModelDoc,
		})
	}
	for _, row := range rows {
		item := selectorItem{
			ID:      row.ID,
			Label:   modelLabel(row),
			Tag:     modelTag(row),
			Doc:     modelDoc(row),
			Current: row.ID == a.pinned,
			Search:  row.ID + " " + row.Name + " " + row.Description,
		}
		if saved != "" && row.ID == saved {
			item.Value = "default"
		}
		items = append(items, item)
	}
	return items
}

func modelSelectorGuidance() string {
	return "no models — /login a provider or edit /scoped-models"
}

func (a *ui) modelSelectorEmpty() string {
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

func (a *ui) loadModels() tea.Cmd {
	a.modelsGen++
	gen := a.modelsGen
	a.modelsLoading = true
	a.modelsErr = nil
	a.refreshOpenModelLists()
	backend := a.opts.Backend
	svc := a.opts.Config
	pin := strings.TrimSpace(a.primaryModel())
	if pin == "" {
		pin = a.model
	}
	driver := a.settingValue("driver")
	ctx := a.ctx
	return func() tea.Msg {
		loadCtx, cancel := context.WithTimeout(ctx, modelsTimeout)
		defer cancel()
		var (
			backendModels []core.Model
			backendErr    error
			catalog       []configops.Model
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
		rows := mergeModels(backendModels, catalog, pin, driver)
		joined := errors.Join(backendErr, catalogErr)
		if len(rows) > 0 {
			joined = nil
		}
		return modelsMsg{gen: gen, rows: rows, err: joined}
	}
}

func (a *ui) reloadModels() tea.Cmd {
	return tea.Batch(a.loadModels())
}

func (a *ui) refreshOpenModelLists() {
	if sel := a.selectorByID(dialogModel); sel != nil {
		sel.SetItemsKeep(a.modelSelectorItems())
		sel.SetEmpty(a.modelSelectorEmpty())
		return
	}
	if sel := a.selectorByID(dialogScoped); sel != nil {
		query := sel.Query()
		sel.SetItemsKeep(a.scopedListItems())
		sel.SetQuery(query)
		sel.Refilter()
		return
	}
	r, ok := a.scopedSlotRole()
	if !ok {
		return
	}
	if sel := a.selectorByID(dialogScopedSlot); sel != nil {
		sel.SetItemsKeep(a.scopedMenuItems(r))
		return
	}
	if sel := a.selectorByID(dialogScopedAdd); sel != nil {
		sel.SetItemsKeep(scopedAddItems(a.scopedCandidates(r)))
	}
}

type modelsMsg struct {
	gen  int
	rows []modelRow
	err  error
}
