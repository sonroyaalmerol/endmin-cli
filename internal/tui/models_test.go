package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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
	catalog := []settings.ConfigModel{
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
	items := m.ui.topSelector().Visible()
	if len(items) != 2 || items[0].ID != autoModelID || items[1].ID != "new/model" {
		t.Fatalf("items = %#v", items)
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

func TestSaveDefaultModelPromotesPrimaryHead(t *testing.T) {
	m, _, _ := newTestApp(t)
	cfg := newFakeConfig().seedChain("primary", "test/one", "test/three")
	m.ui.opts.Config = cfg
	m = drain(t, m, m.ui.saveDefaultModel("test/two"))
	if !hasCall(cfg, "setchain primary=test/two,test/one,test/three") {
		t.Fatalf("calls = %v", cfg.callsMade())
	}
	if m.ui.model != "test/two" {
		t.Fatalf("model = %q", m.ui.model)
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
	m.ui.pinned = "zai/glm"
	m.ui.opts.Config = newFakeConfig().seedChain("primary", "openai/gpt")
	m.ui.openModelSelector()
	view := stripped(m.ui.topSelector().Render(80))
	for _, want := range []string{autoModelLabel, "→ ✓ glm", "[zai]", "default", "Model Name: GLM", "fast", "(2/3)", modelSelectorHint} {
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

func TestStartRunSendsTheStageNeutralModel(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m.handleEvent(core.Event{Type: eventModelUpdate, SessionID: "sess-a", Data: modelUpdateData{Model: "test/two"}})
	if m.ui.model != "test/two" || m.ui.primary != "test/one" {
		t.Fatalf("model = %q primary = %q", m.ui.model, m.ui.primary)
	}
	m = drain(t, m, m.ui.startRun("hello"))
	starts := backend.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %#v", starts)
	}
	if starts[0].Model != m.ui.primary || starts[0].Pin != "" {
		t.Fatalf("task = %#v, want model %q and no pin", starts[0], m.ui.primary)
	}
}

func TestExplicitPickPinsTheNextRun(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m = startTestRun(t, m)
	m.ui.openModelSelector()
	m.ui.topSelector().SetCursorID("test/two")
	m = step(t, m, enterKey())
	if m.ui.pinned != "test/two" {
		t.Fatalf("pinned = %q", m.ui.pinned)
	}
	m = drain(t, m, m.ui.startRun("next"))
	starts := backend.starts()
	if len(starts) != 2 {
		t.Fatalf("starts = %#v", starts)
	}
	if starts[1].Pin != "test/two" || starts[1].Model != m.ui.primary {
		t.Fatalf("task = %#v", starts[1])
	}
}

func TestChoosingAutoUnpinsTheActiveRun(t *testing.T) {
	m, _, run := newTestApp(t)
	m = startTestRun(t, m)
	m.ui.pinned = "test/two"
	m.ui.openModelSelector()
	m.ui.topSelector().SetCursorID(autoModelID)
	m = step(t, m, enterKey())
	if m.ui.pinned != "" {
		t.Fatalf("pinned = %q", m.ui.pinned)
	}
	if run.recordedUnpins() != 1 {
		t.Fatalf("unpins = %d", run.recordedUnpins())
	}
	if slices.Contains(m.ui.cycleModels(), autoModelID) {
		t.Fatalf("cycle models = %v", m.ui.cycleModels())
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
