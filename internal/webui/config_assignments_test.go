package webui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const assignmentLegacyDoc = `{"driver":"api","preferences":["zai/glm-5"],"router":{"mode":"on"},"decider":"legacy","stages":{"plan":["zai/glm-5"]},"roles":{"reviewer":["zai/glm-5"]}}`

func assignmentServer(t *testing.T) (*Server, *settings.Store) {
	t.Helper()
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(assignmentLegacyDoc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "zai-test-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	return s, store
}

func assignmentValues(lists map[string][]string) url.Values {
	values := url.Values{}
	for _, name := range views.AssignmentSlotNames() {
		for _, key := range lists[name] {
			values.Add("slot."+name, key)
		}
	}
	return values
}

func assignmentKeys(body, slot string) []string {
	marker := `name="slot.` + slot + `" value="`
	keys := []string{}
	for _, part := range strings.Split(body, marker)[1:] {
		end := strings.Index(part, `"`)
		if end == -1 {
			continue
		}
		keys = append(keys, part[:end])
	}
	return keys
}

func TestConfigAssignmentsEditRoundTrips(t *testing.T) {
	s, store := assignmentServer(t)
	values := assignmentValues(map[string][]string{"design": {"zai/glm-5", "ollama-cloud/qwen3"}})

	down := configFormHeaders(t, s, "/config/models/assignments/edit?slot=design&op=down&index=0", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if down.Code != http.StatusOK {
		t.Fatalf("down status = %d: %s", down.Code, down.Body.String())
	}
	if got := assignmentKeys(down.Body.String(), "design"); !slices.Equal(got, []string{"ollama-cloud/qwen3", "zai/glm-5"}) {
		t.Fatalf("down order = %v", got)
	}
	if !strings.Contains(down.Body.String(), "Unsaved changes") {
		t.Fatal("the edited card does not report unsaved changes")
	}

	up := configFormHeaders(t, s, "/config/models/assignments/edit?slot=design&op=up&index=1", assignmentValues(map[string][]string{"design": {"ollama-cloud/qwen3", "zai/glm-5"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(up.Body.String(), "design"); !slices.Equal(got, []string{"zai/glm-5", "ollama-cloud/qwen3"}) {
		t.Fatalf("up order = %v", got)
	}

	addValues := assignmentValues(map[string][]string{"design": {"zai/glm-5"}})
	addValues.Set("add.design", "zai/glm-4")
	add := configFormHeaders(t, s, "/config/models/assignments/edit?slot=design&op=add", addValues, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(add.Body.String(), "design"); !slices.Equal(got, []string{"zai/glm-5", "zai/glm-4"}) {
		t.Fatalf("add order = %v", got)
	}

	duplicate := configFormHeaders(t, s, "/config/models/assignments/edit?slot=design&op=add", addValues, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(duplicate.Body.String(), "design"); len(got) != 2 {
		t.Fatalf("duplicate add order = %v", got)
	}

	remove := configFormHeaders(t, s, "/config/models/assignments/edit?slot=design&op=remove&index=1", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if got := assignmentKeys(remove.Body.String(), "design"); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("remove order = %v", got)
	}

	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if len(cfg.Stages["design"]) != 0 {
		t.Fatalf("an unsaved edit reached the config: %v", cfg.Stages["design"])
	}
	if got := cfg.Stages["plan"]; !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("plan stage = %v", got)
	}
}

func TestConfigAssignmentsEditRejectsUnknownSlot(t *testing.T) {
	s, _ := assignmentServer(t)
	values := url.Values{"slot.mystery": {"zai/glm-5"}}
	resp := configForm(t, s, "/config/models/assignments/edit?slot=mystery&op=up&index=0", values, loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "unknown assignment slot") {
		t.Fatalf("response is missing the slot error: %s", resp.Body.String())
	}
}

func TestConfigAssignmentsSaveWritesStagesAndRoles(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.Set("default.model", "zai/glm-5"); err != nil {
		t.Fatalf("Set default.model: %v", err)
	}
	values := assignmentValues(map[string][]string{
		"design":  {"zai/glm-5", "ollama-cloud/qwen3"},
		"execute": {"zai/glm-5"},
		"primary": {"ollama-cloud/qwen3", "zai/glm-5"},
		"scout":   {"zai/glm-5"},
	})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved the model assignments.", "Saved", `hx-swap-oob="beforeend:#toasts"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Stages["design"]; !slices.Equal(got, []string{"zai/glm-5", "ollama-cloud/qwen3"}) {
		t.Fatalf("design stage = %v", got)
	}
	if got := cfg.Stages["execute"]; !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("execute stage = %v", got)
	}
	if len(cfg.Stages["plan"]) != 0 {
		t.Fatalf("plan stage was not cleared: %v", cfg.Stages["plan"])
	}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"ollama-cloud/qwen3", "zai/glm-5"}) {
		t.Fatalf("primary chain = %v", got)
	}
	if got := cfg.Chain(role.Scout); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("scout chain = %v", got)
	}
	if len(cfg.Chain(role.Reviewer)) != 0 {
		t.Fatalf("reviewer chain was not cleared: %v", cfg.Chain(role.Reviewer))
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	for _, legacy := range []string{"preferences", "router", "decider"} {
		if strings.Contains(string(doc), legacy) {
			t.Fatalf("the saved doc still holds %q: %s", legacy, doc)
		}
	}
	value, err := store.String("default.model")
	if err != nil {
		t.Fatalf("String: %v", err)
	}
	if value != "" {
		t.Fatalf("default.model = %q, want it cleared", value)
	}
	page := getConfig(t, s).Body.String()
	for _, want := range []string{`name="slot.design" value="zai/glm-5"`, `name="slot.design" value="ollama-cloud/qwen3"`, `name="slot.primary" value="ollama-cloud/qwen3"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("config page is missing %q", want)
		}
	}
}

func TestConfigAssignmentsSaveRejectsSlotWithoutRunnableModel(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configForm(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"design": {"ollama-cloud/qwen3"}}), loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Design", "none of these models can run", "no API key"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejection is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if len(cfg.Stages["design"]) != 0 {
		t.Fatalf("rejected save wrote the stage: %v", cfg.Stages["design"])
	}
}

func TestConfigAssignmentsSaveAcceptsMixedStageUnderAgyDriver(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"acp"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	values := assignmentValues(map[string][]string{"research": {"zai/glm-5", "antigravity/x"}})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "Saved the model assignments.") {
		t.Fatalf("save response is missing the confirmation: %s", resp.Body.String())
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Stages["research"]; !slices.Equal(got, []string{"zai/glm-5", "antigravity/x"}) {
		t.Fatalf("research stage = %v", got)
	}
}

func TestConfigAssignmentsSaveAcceptsAgyWorkerRoleUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{err: fmt.Errorf("agy: boom")}
	})
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	values := assignmentValues(map[string][]string{"reviewer": {"antigravity/gemini-3-pro"}})
	resp := configFormHeaders(t, s, "/config/models/assignments", values, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved the model assignments.", "run time", "checked by the agy CLI at run time"} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "not runnable") {
		t.Fatalf("the agy worker model is flagged as an error: %s", body)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(role.Reviewer); !slices.Equal(got, []string{"antigravity/gemini-3-pro"}) {
		t.Fatalf("reviewer chain = %v", got)
	}
}

func TestConfigAssignmentsSaveRejectsAgyStageUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configForm(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"research": {"antigravity/gemini-3-pro"}}), loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Research", "antigravity/gemini-3-pro", "antigravity models need the agy CLI, which is not available here"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejection is missing %q: %s", want, body)
		}
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if len(cfg.Stages["research"]) != 0 {
		t.Fatalf("rejected save wrote the stage: %v", cfg.Stages["research"])
	}
}

func TestConfigAssignmentsCardShowsLegacyDefaultModel(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.Set("default.model", "zai/glm-5"); err != nil {
		t.Fatalf("Set default.model: %v", err)
	}
	body := getConfig(t, s).Body.String()
	for _, want := range []string{"A legacy default model", "zai/glm-5", "saving assignments clears it"} {
		if !strings.Contains(body, want) {
			t.Fatalf("assignment card is missing %q", want)
		}
	}
	if strings.Contains(body, `data-setting="default.model"`) {
		t.Fatal("config page still renders default.model as an editable field")
	}
	resp := configFormHeaders(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"design": {"zai/glm-5"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "A legacy default model") {
		t.Fatal("the legacy note survives a save")
	}
	if value, err := store.String("default.model"); err != nil || value != "" {
		t.Fatalf("default.model = (%q, %v), want it cleared", value, err)
	}
}

func TestConfigAssignmentsHTMXRejectionSwapsCard(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configFormHeaders(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"design": {"ollama-cloud/qwen3"}}), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("htmx rejection status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "none of these models can run") {
		t.Fatalf("htmx rejection is missing the inline error: %s", resp.Body.String())
	}
}

func TestConfigPageRendersAssignmentCardWithReasons(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","stages":{"design":["ollama-cloud/qwen3"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	body := getConfig(t, s).Body.String()
	for _, want := range []string{`id="model-assignments"`, "Model assignments", "Design", "ollama-cloud/qwen3", "not runnable", "no API key", "Classifier (scope check)", "Primary (fallback for stages)"} {
		if !strings.Contains(body, want) {
			t.Fatalf("config page is missing %q", want)
		}
	}
	if strings.Contains(body, `name="pref"`) {
		t.Fatal("config page still renders the legacy preferences editor")
	}
}

func TestProviderQuickSavePrependsPrimaryWithoutLegacyWrites(t *testing.T) {
	s := quickTestOperatorServer(t)
	if err := s.opts.Settings.SetModelConfig([]byte(`{"roles":{"primary":["zai/glm-5"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	rec := quickTestSave(t, s, url.Values{"preset": {"openai"}, "key": {quickTestKey}, "model": {"gpt-5"}, "default": {"true"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	cfg := quickTestModelConfig(t, s)
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"openai/gpt-5", "zai/glm-5"}) {
		t.Fatalf("primary = %v", got)
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if strings.Contains(string(doc), "preferences") {
		t.Fatalf("the quick card wrote preferences: %s", doc)
	}
	value, err := s.opts.Settings.String("default.model")
	if err != nil {
		t.Fatalf("String: %v", err)
	}
	if value != "" {
		t.Fatalf("the quick card wrote default.model = %q", value)
	}
}

func seedCachedModels(s *Server, models ...core.Model) {
	s.modelsMu.Lock()
	s.models = models
	s.modelsLoaded = true
	s.modelsAt = s.now()
	s.modelsMu.Unlock()
}

func TestModelOptionsAntigravityNoDuplicates(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"agy","stages":{"research":["antigravity/a"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "zai-test-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "a", Name: "Alpha"}, core.Model{ID: "b", Name: "Beta"})
	options := s.modelOptions(t.Context())
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.ID)
	}
	if !slices.Equal(values, []string{"antigravity/a", "antigravity/b"}) {
		t.Fatalf("model options = %v, want [antigravity/a antigravity/b]", values)
	}
	for _, option := range options {
		if option.ID == "antigravity/a" && option.Name != "Alpha" {
			t.Fatalf("option antigravity/a name = %q", option.Name)
		}
	}
}

func TestModelOptionsIncludeAntigravityModels(t *testing.T) {
	s, store := newSettingsServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","stages":{"research":["antigravity/a"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "a", Name: "Alpha"}, core.Model{ID: "b", Name: "Beta"})
	options := s.modelOptions(t.Context())
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.ID)
	}
	for _, want := range []string{"antigravity/a", "antigravity/b"} {
		if !slices.Contains(values, want) {
			t.Fatalf("model options are missing %q: %v", want, values)
		}
	}
}

func TestAssignmentCatalogLabelsNeverRepeatTheKey(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"api","stages":{"plan":["zai/glm-5"]},"roles":{"reviewer":["antigravity/x"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	cat := s.assignmentCatalog(t.Context())
	if len(cat.entries) == 0 {
		t.Fatal("the catalog is empty")
	}
	labels := map[string]string{}
	for _, entry := range cat.entries {
		if strings.Contains(entry.Label, entry.Key) {
			t.Fatalf("the label %q repeats the key %q", entry.Label, entry.Key)
		}
		labels[entry.Key] = entry.Label
	}
	if got := labels["zai/glm-5"]; got != "Z.ai · glm-5" {
		t.Fatalf("zai label = %q", got)
	}
	if got := labels["antigravity/x"]; got != "Antigravity · x" {
		t.Fatalf("antigravity label = %q", got)
	}
}

func seedListingProvider(t *testing.T, store *settings.Store, baseURL, name string) {
	t.Helper()
	doc := fmt.Sprintf(`{"driver":"api","providers":{%q:{"baseURL":%q}}}`, name, baseURL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName(name), "fake-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
}

func listingServer(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m2"},{"id":"m1"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAssignmentCatalogListsProviderModels(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = inventory.NewProviderLister()
	})
	seedListingProvider(t, store, fake.URL, "fake")
	cat := s.assignmentCatalog(t.Context())
	entries := map[string]views.AssignmentModel{}
	for _, entry := range cat.entries {
		entries[entry.Key] = entry
	}
	for _, key := range []string{"fake/m1", "fake/m2"} {
		if _, ok := entries[key]; !ok {
			t.Fatalf("the catalog is missing %q: %+v", key, cat.entries)
		}
		if ok, reason := cat.runnable(key, false); !ok {
			t.Fatalf("%q is not runnable: %s", key, reason)
		}
	}
	values := make([]string, 0, len(cat.entries))
	for _, option := range s.modelOptions(t.Context()) {
		values = append(values, option.ID)
	}
	for _, key := range []string{"fake/m1", "fake/m2"} {
		if !slices.Contains(values, key) {
			t.Fatalf("model options are missing %q: %v", key, values)
		}
	}
	if len(cat.listings) != 1 || cat.listings[0].Provider != "fake" || len(cat.listings[0].Models) != 2 {
		t.Fatalf("listings = %+v", cat.listings)
	}
	body := getConfig(t, s).Body.String()
	if !strings.Contains(body, "Fake · 2 models") {
		t.Fatalf("the assignment card is missing the listing note: %s", body)
	}
}

func TestAssignmentSaveInvalidatesProviderListings(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = inventory.NewProviderLister()
	})
	seedListingProvider(t, store, fake.URL, "fake")
	if body := getConfig(t, s).Body.String(); !strings.Contains(body, "Fake · 2 models") {
		t.Fatalf("the first render is missing the listing note: %s", body)
	}
	values := assignmentValues(map[string][]string{"design": {"fake/m1"}})
	resp := configForm(t, s, "/config/models/assignments", values, loopbackAddr)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d: %s", resp.Code, resp.Body.String())
	}
	getConfig(t, s)
	if got := hits.Load(); got != 2 {
		t.Fatalf("provider requests = %d, want a refetch after the save", got)
	}
}

func TestAssignmentCatalogWithoutAListerMakesNoRequests(t *testing.T) {
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServer(t)
	seedListingProvider(t, store, fake.URL, "fake")
	_ = s.assignmentCatalog(t.Context())
	_ = s.modelOptions(t.Context())
	_ = getConfig(t, s)
	if got := hits.Load(); got != 0 {
		t.Fatalf("provider requests = %d, want 0 without a lister", got)
	}
}

type stubAgyModels struct {
	models []ports.Model
	err    error
	hits   *atomic.Int64
}

func (s stubAgyModels) Models(context.Context) ([]ports.Model, error) {
	if s.hits != nil {
		s.hits.Add(1)
	}
	return s.models, s.err
}

func TestAssignmentCatalogChecksAgyModelsUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{models: []ports.Model{{Provider: "antigravity", ID: "x", Name: "X"}}}
	})
	seedListingProvider(t, store, "http://127.0.0.1:1", "fake")
	cat := s.assignmentCatalog(t.Context())
	if ok, reason := cat.runnable("antigravity/x", false); !ok {
		t.Fatalf("antigravity/x is not runnable: %s", reason)
	}
	if ok, reason := cat.runnable("antigravity/z", false); ok || reason != "the agy CLI does not list this model" {
		t.Fatalf("antigravity/z = (%v, %q)", ok, reason)
	}
	if ok, reason := cat.runnable("antigravity/x", true); !ok {
		t.Fatalf("stage antigravity/x = (%v, %q)", ok, reason)
	}
	keys := make([]string, 0, len(cat.entries))
	for _, entry := range cat.entries {
		keys = append(keys, entry.Key)
	}
	if !slices.Contains(keys, "antigravity/x") {
		t.Fatalf("the catalog is missing antigravity/x: %v", keys)
	}
}

func TestAssignmentCatalogAgyListingFailureFallsBackToRuntimeCheck(t *testing.T) {
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{err: fmt.Errorf("agy: boom")}
	})
	seedListingProvider(t, store, "http://127.0.0.1:1", "fake")
	cat := s.assignmentCatalog(t.Context())
	if ok, reason := cat.runnable("antigravity/z", false); !ok || reason != assignmentAgyRuntimeReason {
		t.Fatalf("antigravity/z = (%v, %q)", ok, reason)
	}
	if ok, reason := cat.runnable("antigravity/z", true); ok || reason != "the agy CLI could not list its models: agy: boom" {
		t.Fatalf("stage antigravity/z = (%v, %q)", ok, reason)
	}
}

func TestAssignmentCatalogIncludesAgyModelsWithoutADriverGate(t *testing.T) {
	var hits atomic.Int64
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.AgyModels = stubAgyModels{models: []ports.Model{{Provider: "antigravity", ID: "x"}}, hits: &hits}
	})
	if err := store.SetModelConfig([]byte(`{"driver":"agy"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	cat := s.assignmentCatalog(t.Context())
	if got := hits.Load(); got == 0 {
		t.Fatal("agy listings = 0, want the antigravity catalog to be probed")
	}
	if ok, reason := cat.runnable("antigravity/x", false); !ok {
		t.Fatalf("antigravity/x is not runnable: %s", reason)
	}
	if ok, reason := cat.runnable("antigravity/x", true); !ok {
		t.Fatalf("stage antigravity/x = (%v, %q)", ok, reason)
	}
}

func assignmentOptionsRequest(t *testing.T, s *Server, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/config/models/assignments/options?"+values.Encode(), nil)
	req.RemoteAddr = loopbackAddr
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func assignmentOptionsServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	var hits atomic.Int64
	fake := listingServer(t, &hits)
	s, store := newSettingsServerOptions(t, func(o *Options) {
		o.ProviderModels = inventory.NewProviderLister()
		o.AgyModels = stubAgyModels{models: []ports.Model{
			{Provider: "antigravity", ID: "a", Name: "Alpha"},
			{Provider: "antigravity", ID: "b", Name: "Beta"},
		}}
	})
	doc := fmt.Sprintf(`{"providers":{"fake":{"baseURL":%q}}}`, fake.URL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("fake"), "fake-key"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	seedCachedModels(s, core.Model{ID: "antigravity/a", Name: "Alpha"}, core.Model{ID: "antigravity/b", Name: "Beta"})
	return s, fake
}

func TestAssignmentOptionsGroupByProvider(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	values := url.Values{"slot": {"research"}, "slot.research": {"antigravity/a"}}
	resp := assignmentOptionsRequest(t, s, values)
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Antigravity", "Fake", `data-value="antigravity/b"`, `data-value="fake/m1"`, `data-value="fake/m2"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("options are missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, `data-value="antigravity/a"`) {
		t.Fatalf("options list a model already in the slot: %s", body)
	}
	if strings.Index(body, "Antigravity") > strings.Index(body, "Fake") {
		t.Fatalf("Antigravity is not the first group: %s", body)
	}
}

func TestAssignmentOptionsFilterByQuery(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"research"}, "add.research": {"m1"}})
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	if !strings.Contains(body, `data-value="fake/m1"`) {
		t.Fatalf("the filtered options are missing fake/m1: %s", body)
	}
	for _, unwanted := range []string{`data-value="fake/m2"`, `data-value="antigravity/a"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("the filtered options still hold %q: %s", unwanted, body)
		}
	}
}

func TestAssignmentOptionsCustomRow(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	custom := assignmentOptionsRequest(t, s, url.Values{"slot": {"research"}, "add.research": {"foo/bar"}})
	if custom.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", custom.Code, custom.Body.String())
	}
	body := custom.Body.String()
	if !strings.Contains(body, assignmentCustomGroup) || !strings.Contains(body, `data-value="foo/bar"`) {
		t.Fatalf("the custom row is missing: %s", body)
	}
	plain := assignmentOptionsRequest(t, s, url.Values{"slot": {"research"}, "add.research": {"foo"}})
	if strings.Contains(plain.Body.String(), assignmentCustomGroup) {
		t.Fatalf("a bare id produced a custom row: %s", plain.Body.String())
	}
}

func TestAssignmentOptionsEmptyState(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"research"}, "add.research": {"nothing-matches"}})
	if resp.Code != http.StatusOK {
		t.Fatalf("options status = %d: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	if !strings.Contains(body, "No runnable models match") {
		t.Fatalf("the empty state is missing: %s", body)
	}
	if strings.Contains(body, "data-ui-combo-option") {
		t.Fatalf("the empty state offers a selectable row: %s", body)
	}
}

func TestAssignmentOptionsRejectsUnknownSlot(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	resp := assignmentOptionsRequest(t, s, url.Values{"slot": {"mystery"}})
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", resp.Code, resp.Body.String())
	}
}

func TestConfigPageAssignmentsRenderPicker(t *testing.T) {
	s, _ := assignmentOptionsServer(t)
	body := getConfig(t, s).Body.String()
	for _, want := range []string{`data-ui-combo-submit="assignment-add-research"`, `id="assignment-add-research"`, `name="add.research"`, `hx-get="/config/models/assignments/options?slot=research"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the assignment card is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "assignment-"+"model-options") {
		t.Fatalf("the assignment card still renders the shared datalist: %s", body)
	}
}
