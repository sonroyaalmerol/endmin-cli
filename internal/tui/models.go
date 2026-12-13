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
)

const (
	modelsTimeout = 15 * time.Second
	agyDriverName = "agy"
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

func (a *app) modelRows() []modelRow {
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

func (a *app) modelSelectorItems() []selectorItem {
	rows := a.modelRows()
	items := make([]selectorItem, 0, len(rows))
	for _, row := range rows {
		label := row.ID
		if row.Unavailable {
			label += " [unavailable]"
		}
		items = append(items, selectorItem{id: row.ID, label: label, detail: row.Name})
	}
	return items
}

func modelSelectorGuidance() string {
	return "no models — /login a provider or edit /stage-models"
}

func (a *app) modelSelectorEmpty() string {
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

func (a *app) loadModels() tea.Cmd {
	a.modelsGen++
	gen := a.modelsGen
	a.modelsLoading = true
	a.modelsErr = nil
	backend := a.opts.Backend
	svc := a.opts.Config
	pin := strings.TrimSpace(a.settingValue("default.model"))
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

func (a *app) reloadModels() tea.Cmd {
	return tea.Batch(a.loadModels())
}

func (a *app) refreshOpenModelLists() {
	if a.sel == nil || a.selKind == selNone {
		return
	}
	switch {
	case a.selKind == selModel:
		a.sel.setItemsKeep(a.modelSelectorItems())
		a.sel.empty = a.modelSelectorEmpty()
	case a.selKind == selDialog && a.sel.title == "Scoped models":
		a.sel.setItemsKeep(scopedItems(a.models, scopedEnabledIDs(a.sel.items)))
	case a.selKind == selDialog && strings.HasPrefix(a.sel.title, "Add to "):
		a.sel.setItemsKeep(stageAddItems(a.models))
	}
}

func scopedEnabledIDs(items []selectorItem) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if strings.HasPrefix(item.label, "[x] ") {
			out = append(out, item.id)
		}
	}
	return out
}
