package webui

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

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
	for _, want := range []string{"Design", "no model in the list is runnable", "no API key"} {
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

func TestConfigAssignmentsSaveRejectsProviderModelForAgyDriver(t *testing.T) {
	s, store := assignmentServer(t)
	if err := store.SetModelConfig([]byte(`{"driver":"acp"}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	resp := configForm(t, s, "/config/models/assignments", assignmentValues(map[string][]string{"research": {"zai/glm-5"}}), loopbackAddr)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Research", "zai/glm-5", "antigravity"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejection is missing %q: %s", want, body)
		}
	}
}

func TestConfigAssignmentsSaveAcceptsAgyWorkerRoleUnderAPIDriver(t *testing.T) {
	s, store := newSettingsServer(t)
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
	for _, want := range []string{"Research", "antigravity/gemini-3-pro", "antigravity is not the active driver"} {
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
	if !strings.Contains(resp.Body.String(), "no model in the list is runnable") {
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
