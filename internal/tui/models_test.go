package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
)

func modelIDsOf(rows []modelRow) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func TestMergeModelsOrderAndDedupe(t *testing.T) {
	backend := []core.Model{
		{ID: "zai/next", Name: "Next"},
		{ID: "zai/next", Name: "Duplicate"},
		{ID: "foo", Name: "foo"},
	}
	catalog := []configops.Model{
		{ID: "zai/glm", Provider: "zai"},
		{ID: "openai/gpt", Provider: "openai"},
	}
	rows := mergeModels(backend, catalog, "zai/missing", "api")
	want := []string{"zai/next", "openai/gpt", "zai/glm", "zai/missing"}
	if ids := modelIDsOf(rows); !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if rows[0].Name != "Next" {
		t.Fatalf("name = %q", rows[0].Name)
	}
	if !rows[len(rows)-1].Unavailable {
		t.Fatalf("pin row = %#v", rows[len(rows)-1])
	}
	for _, row := range rows {
		if row.Name == row.ID {
			t.Fatalf("row repeats the id in the name: %#v", row)
		}
	}
}

func TestMergeModelsPinPresentIsNotDuplicated(t *testing.T) {
	backend := []core.Model{{ID: "zai/next", Name: "Next"}}
	rows := mergeModels(backend, nil, "zai/next", "api")
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0].Unavailable {
		t.Fatalf("row = %#v", rows[0])
	}
}

func TestMergeModelsDropsBareIDsForAPIDriver(t *testing.T) {
	rows := mergeModels([]core.Model{{ID: "gemini", Name: "Gemini"}}, nil, "", "api")
	if len(rows) != 0 {
		t.Fatalf("rows = %#v", rows)
	}
	rows = mergeModels([]core.Model{{ID: "gemini", Name: "Gemini"}}, nil, "", "agy")
	if len(rows) != 1 || rows[0].ID != "gemini" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestStaleModelsMsgIsDropped(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.modelsGen = 5
	m.ui.models = []core.Model{{ID: "keep/me"}}
	m = step(t, m, modelsMsg{gen: 4, rows: []modelRow{{ID: "new/model"}}})
	if ids := []string{m.models[0].ID}; !slices.Equal(ids, []string{"keep/me"}) {
		t.Fatalf("models = %#v", m.models)
	}
}

func TestModelsMsgRefillsOpenSelector(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.models = []core.Model{{ID: "old/model"}}
	m.ui.openModelSelector()
	m = step(t, m, modelsMsg{gen: m.modelsGen, rows: []modelRow{{ID: "new/model", Provider: "new"}}})
	if m.ui.topSelector() == nil {
		t.Fatal("selector closed")
	}
	if len(m.ui.topSelector().Visible()) != 1 || m.ui.topSelector().Visible()[0].ID != "new/model" {
		t.Fatalf("items = %#v", m.ui.topSelector().Visible())
	}
}

func TestLoginReloadsModels(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m.ui.opts.Config = newFakeConfig()
	before := backend.modelsCall
	m = runCommand(t, m, "/login anthropic")
	m.ed.setValue("sk-test")
	m = step(t, m, enterKey())
	if backend.modelsCall <= before {
		t.Fatalf("models were not reloaded: %d", backend.modelsCall)
	}
	if m.ui.modelsLoading {
		t.Fatal("loading should be cleared")
	}
}

func TestDefaultModelSettingReloadsModels(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m.ui.opts.Config = newFakeConfig()
	before := backend.modelsCall
	m = drain(t, m, m.ui.saveSetting("default.model", "test/two"))
	if backend.modelsCall <= before {
		t.Fatalf("models were not reloaded: %d", backend.modelsCall)
	}
	if m.ui.modelsLoading {
		t.Fatal("loading should be cleared")
	}
}

func TestModelSelectorEmptyMessages(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.models = nil
	m.ui.rows = nil
	m.ui.openModelSelector()
	if view := stripped(m.ui.topSelector().Render(80)); !strings.Contains(view, "no models — /login") {
		t.Fatalf("view = %q", view)
	}
	m.ui.modelsLoading = true
	m.ui.openModelSelector()
	if view := stripped(m.ui.topSelector().Render(80)); !strings.Contains(view, "loading models…") {
		t.Fatalf("view = %q", view)
	}
	m.ui.modelsLoading = false
	m.ui.modelsErr = errors.New("boom")
	m.ui.openModelSelector()
	if view := stripped(m.ui.topSelector().Render(80)); !strings.Contains(view, "boom") {
		t.Fatalf("view = %q", view)
	}
}

func TestModelSelectorEmptyLeadsWithGuidance(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.models = nil
	m.ui.rows = nil
	m.ui.modelsLoading = false
	m.ui.modelsErr = core.ErrNoPrimaryModel
	m.ui.openModelSelector()
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, modelSelectorGuidance()) {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, core.ErrNoPrimaryModel.Error()) {
		t.Fatalf("view = %q", view)
	}
	m.ui.modelsErr = errors.New("catalog boom")
	m.ui.openModelSelector()
	view = stripped(m.ui.topSelector().Render(80))
	guide := strings.Index(view, modelSelectorGuidance())
	problem := strings.Index(view, "catalog boom")
	if guide < 0 || problem < guide {
		t.Fatalf("view = %q", view)
	}
}

func TestLoadModelsDropsTheErrorWhenRowsExist(t *testing.T) {
	m, backend, _ := newTestApp(t)
	backend.modelsErr = core.ErrNoPrimaryModel
	m.ui.opts.Config = newFakeConfig()
	m = drain(t, m, m.ui.loadModels())
	if m.ui.modelsErr != nil {
		t.Fatalf("modelsErr = %v", m.ui.modelsErr)
	}
	if len(m.ui.rows) == 0 {
		t.Fatal("expected rows")
	}
}

func TestLoadModelsKeepsTheErrorWhenNoRows(t *testing.T) {
	m, backend, _ := newTestApp(t)
	backend.models = nil
	backend.modelsErr = core.ErrNoPrimaryModel
	m.ui.model = ""
	m.ui.opts.Config = newFakeConfig()
	m = drain(t, m, m.ui.loadModels())
	if m.ui.modelsErr == nil {
		t.Fatal("expected an error")
	}
	m.ui.openModelSelector()
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, modelSelectorGuidance()) {
		t.Fatalf("view = %q", view)
	}
	if strings.Contains(view, core.ErrNoPrimaryModel.Error()) {
		t.Fatalf("view = %q", view)
	}
}

func TestModelSelectorRows(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.rows = []modelRow{
		{ID: "zai/glm", Provider: "zai", Name: "GLM", Description: "fast"},
		{ID: "openai/gpt", Provider: "openai"},
	}
	m.ui.models = rowsToModels(m.ui.rows)
	m.ui.model = "zai/glm"
	m.ui.opts.Config = newFakeConfig().seed("default.model", "openai/gpt")
	m.ui.openModelSelector()
	view := stripped(m.ui.topSelector().Render(80))
	for _, want := range []string{"→ ✓ glm", "[zai]", "default", "Model Name: GLM", "fast", "(1/2)", modelSelectorHint} {
		if !strings.Contains(view, want) {
			t.Fatalf("view = %q, want %q", view, want)
		}
	}
	if strings.Contains(view, "zai/glm  zai/glm") {
		t.Fatalf("view = %q", view)
	}
	item, ok := m.ui.topSelector().Selected()
	if !ok || item.ID != "zai/glm" || !item.Current {
		t.Fatalf("selected = %#v", item)
	}
}

func TestModelSelectorLoadingMessage(t *testing.T) {
	m, _, _ := newTestApp(t)
	m.ui.rows = nil
	m.ui.models = nil
	m.ui.model = ""
	m.ui.modelsLoading = true
	m.ui.openModelSelector()
	view := stripped(m.ui.topSelector().Render(80))
	if !strings.Contains(view, "loading models…") {
		t.Fatalf("view = %q", view)
	}
	m = step(t, m, modelsMsg{gen: m.modelsGen, rows: []modelRow{{ID: "zai/glm", Provider: "zai"}}})
	if m.ui.topSelector() == nil {
		t.Fatal("selector closed")
	}
	view = stripped(m.ui.topSelector().Render(80))
	if strings.Contains(view, "loading models…") || !strings.Contains(view, "glm") {
		t.Fatalf("view = %q", view)
	}
}
