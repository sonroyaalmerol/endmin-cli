package webui

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func structuredModelValues() url.Values {
	return url.Values{
		"role.primary":              {"zai/glm-5"},
		"role.scout":                {"ollama-cloud/qwen3", "zai/glm-5"},
		"exclude":                   {"deepseek"},
		"provider.row":              {"p0", "p1"},
		"provider.p0.name":          {"proxy"},
		"provider.p0.baseURL":       {"https://proxy.example/v1"},
		"provider.p0.apiKeyEnv":     {"PROXY_KEY"},
		"provider.p0.jsonSchema":    {"true"},
		"provider.p1.name":          {"spare"},
		"provider.p1.baseURL":       {"https://spare.example/v1"},
		"provider.p1.tools":         {"true"},
		"maxTokens.row":             {"m0"},
		"maxTokens.m0.key":          {"zai/glm-5"},
		"maxTokens.m0.value":        {"128000"},
		"contextWindows.row":        {"c0"},
		"contextWindows.c0.key":     {"zai/glm-5"},
		"contextWindows.c0.value":   {"200000"},
		"skills.mode":               {"lexical"},
		"skills.max":                {"7"},
		"evidence.enabled":          {"false"},
		"evidence.gate":             {"strict"},
		"evidence.coverage":         {"true"},
		"evidence.precise":          {"true"},
		"evidence.maxCheckMs":       {"1500"},
		"evidence.preExecuteChecks": {"true"},
		"shellGuard.mode":           {"off"},
		"fastBreaker.mode":          {"warn"},
		"fastBreaker.redStage":      {"plan"},
		"fastBreaker.autoTune":      {"true"},
		"fastBreaker.yellowTokens":  {"1000"},
		"fastBreaker.redTokens":     {"2000"},
		"fastBreaker.yellowTurns":   {"3"},
		"fastBreaker.redTurns":      {"6"},
		"fastBreaker.spendBudget":   {"9000"},
		// A legacy driver value must stay inert: it is neither rendered nor
		// written back, because every model key names its own provider.
		"driver":  {"api"},
		"presets": {`[{"name":"claude","maxNudges":1}]`},
	}
}

func TestModelDocFromFormBuildsStructuredDoc(t *testing.T) {
	doc, err := modelDocFromForm(nil, structuredModelValues())
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatalf("modelconfig.Parse: %v\n%s", err, doc)
	}
	scout := cfg.Chain("scout")
	if len(scout) != 2 || scout[0] != "ollama-cloud/qwen3" || scout[1] != "zai/glm-5" {
		t.Fatalf("scout chain = %v", scout)
	}
	if primary := cfg.Chain("primary"); !slices.Equal(primary, []string{"zai/glm-5"}) {
		t.Fatalf("primary chain = %v", primary)
	}
	if len(cfg.ExcludeProviders) != 1 || cfg.ExcludeProviders[0] != "deepseek" {
		t.Fatalf("excludeProviders = %v", cfg.ExcludeProviders)
	}
	proxy, ok := cfg.Providers["proxy"]
	if !ok {
		t.Fatalf("proxy provider missing: %v", cfg.Providers)
	}
	if proxy.BaseURL != "https://proxy.example/v1" || proxy.APIKeyEnv != "PROXY_KEY" || !proxy.SupportsJSONSchema() || proxy.SupportsTools() {
		t.Fatalf("proxy provider = %+v", proxy)
	}
	spare, ok := cfg.Providers["spare"]
	if !ok || !spare.SupportsTools() {
		t.Fatalf("spare provider = %+v ok=%v", spare, ok)
	}
	if cfg.MaxTokensFor("zai/glm-5") != 128000 {
		t.Fatalf("maxTokens = %v", cfg.MaxTokens)
	}
	if cfg.ContextWindowFor("zai/glm-5") != 200000 {
		t.Fatalf("contextWindows = %v", cfg.ContextWindows)
	}
	if cfg.Skills == nil || cfg.Skills.Mode != "lexical" || cfg.Skills.Max != 7 {
		t.Fatalf("skills = %+v", cfg.Skills)
	}
	if cfg.Evidence == nil || cfg.Evidence.Enabled == nil || *cfg.Evidence.Enabled {
		t.Fatalf("evidence.enabled = %+v", cfg.Evidence)
	}
	if cfg.Evidence.Gate != "strict" || !cfg.Evidence.Coverage || !cfg.Evidence.Precise || cfg.Evidence.MaxCheckMS != 1500 {
		t.Fatalf("evidence = %+v", cfg.Evidence)
	}
	if cfg.ShellGuard == nil || cfg.ShellGuard.Mode != "off" {
		t.Fatalf("shellGuard = %+v", cfg.ShellGuard)
	}
	if cfg.FastBreaker == nil || cfg.FastBreaker.Mode != "warn" || cfg.FastBreaker.RedStage != "plan" || !cfg.FastBreaker.AutoTune {
		t.Fatalf("fastBreaker = %+v", cfg.FastBreaker)
	}
	if cfg.FastBreaker.YellowTokens != 1000 || cfg.FastBreaker.RedTokens != 2000 || cfg.FastBreaker.YellowTurns != 3 || cfg.FastBreaker.RedTurns != 6 || cfg.FastBreaker.SpendBudget != 9000 {
		t.Fatalf("fastBreaker numbers = %+v", cfg.FastBreaker)
	}
	if len(cfg.Presets) != 1 || cfg.Presets[0].Name != "claude" {
		t.Fatalf("presets = %+v", cfg.Presets)
	}
}

func TestModelDocFromFormOmitsEmptyValues(t *testing.T) {
	base := []byte(`{"preferences":["zai/glm-5"],"maxTokens":{"zai/glm-5":100},"driver":"api","roles":{"primary":["zai/glm-5"]}}`)
	doc, err := modelDocFromForm(base, url.Values{})
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	if strings.TrimSpace(string(doc)) != "{}" {
		t.Fatalf("doc = %s, want {}", doc)
	}
}

func TestModelDocFromFormRejectsUnknownTopLevelKeys(t *testing.T) {
	base := []byte(`{"future":{"mode":"on"}}`)
	doc, err := modelDocFromForm(base, url.Values{"driver": {"api"}})
	if err == nil {
		t.Fatalf("unparseable base accepted: %s", doc)
	}
}

func TestModelDocFromFormRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		form  url.Values
		field string
	}{
		{name: "presets", form: url.Values{"presets": {"[oops"}}, field: "presets"},
		{name: "max tokens", form: url.Values{"maxTokens.row": {"m0"}, "maxTokens.m0.key": {"zai/glm-5"}, "maxTokens.m0.value": {"abc"}}, field: "maxTokens.zai/glm-5"},
		{name: "context windows", form: url.Values{"contextWindows.row": {"c0"}, "contextWindows.c0.key": {"zai/glm-5"}, "contextWindows.c0.value": {"big"}}, field: "contextWindows.zai/glm-5"},
		{name: "skills max", form: url.Values{"skills.max": {"many"}}, field: "skills.max"},
		{name: "evidence max", form: url.Values{"evidence.maxCheckMs": {"fast"}}, field: "evidence.maxCheckMs"},
		{name: "fast breaker", form: url.Values{"fastBreaker.yellowTokens": {"lots"}}, field: "fastBreaker.yellowTokens"},
		{name: "fast spend budget", form: url.Values{"fastBreaker.spendBudget": {"lots"}}, field: "fastBreaker.spendBudget"},
		{name: "provider without name", form: url.Values{"provider.row": {"p0"}, "provider.p0.baseURL": {"https://x.example"}}, field: "providers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := modelDocFromForm(nil, tc.form)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("error = %q, want it to name %q", err, tc.field)
			}
		})
	}
}

func TestModelDocFromFormExcludeStillValidated(t *testing.T) {
	doc, err := modelDocFromForm(nil, url.Values{"exclude": {"bad/provider"}})
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	if _, err := modelconfig.Parse(doc, nil); err == nil {
		t.Fatalf("invalid exclude provider accepted: %s", doc)
	}
}

func TestConfigModelFormFromDocRoundTrips(t *testing.T) {
	doc, err := modelDocFromForm(nil, structuredModelValues())
	if err != nil {
		t.Fatalf("modelDocFromForm: %v", err)
	}
	form := modelFormFromDoc(doc)
	if form.Error != "" {
		t.Fatalf("form error = %q", form.Error)
	}
	if len(form.Providers) != 2 || form.Providers[0].Name != "proxy" || !form.Providers[0].JSONSchema {
		t.Fatalf("providers = %+v", form.Providers)
	}
	if form.SkillsMode != "lexical" || form.SkillsMax != "7" {
		t.Fatalf("skills = %q/%q", form.SkillsMode, form.SkillsMax)
	}
	// The legacy driver field is gone: every model key names its own provider,
	// so the form never carries a driver value back into the document.
	if form.PresetsJSON == "" {
		t.Fatalf("presets = %q", form.PresetsJSON)
	}
	again, err := modelDocFromForm([]byte(form.RawDoc), formValuesFromForm(form))
	if err != nil {
		t.Fatalf("modelDocFromForm round trip: %v", err)
	}
	if strings.TrimSpace(string(again)) != strings.TrimSpace(string(doc)) {
		t.Fatalf("round trip doc mismatch:\n%s\n%s", again, doc)
	}
}

func formValuesFromForm(form views.ConfigModelForm) url.Values {
	values := url.Values{}
	for _, chain := range form.Roles {
		for _, item := range chain.Chain {
			values.Add("role."+chain.Name, item)
		}
	}
	for _, toggle := range form.Exclude {
		if toggle.Excluded {
			values.Add("exclude", toggle.Name)
		}
	}
	for _, row := range form.Providers {
		values.Add("provider.row", row.Token)
		values.Set("provider."+row.Token+".name", row.Name)
		values.Set("provider."+row.Token+".baseURL", row.BaseURL)
		values.Set("provider."+row.Token+".apiKeyEnv", row.APIKeyEnv)
		if row.JSONSchema {
			values.Set("provider."+row.Token+".jsonSchema", "true")
		}
		if row.Tools {
			values.Set("provider."+row.Token+".tools", "true")
		}
	}
	for _, prefix := range []string{"maxTokens", "contextWindows"} {
		rows := form.MaxTokens
		if prefix == "contextWindows" {
			rows = form.ContextWindows
		}
		for _, row := range rows {
			values.Add(prefix+".row", row.Token)
			values.Set(prefix+"."+row.Token+".key", row.Key)
			values.Set(prefix+"."+row.Token+".value", row.Value)
		}
	}
	values.Set("skills.mode", form.SkillsMode)
	values.Set("skills.max", form.SkillsMax)
	values.Set("evidence.enabled", form.EvidenceEnabled)
	values.Set("evidence.gate", form.EvidenceGate)
	if form.EvidenceCoverage {
		values.Set("evidence.coverage", "true")
	}
	if form.EvidencePrecise {
		values.Set("evidence.precise", "true")
	}
	values.Set("evidence.maxCheckMs", form.EvidenceMaxCheck)
	values.Set("evidence.preExecuteChecks", form.EvidencePreExec)
	values.Set("shellGuard.mode", form.ShellGuardMode)
	values.Set("fastBreaker.mode", form.FastMode)
	values.Set("fastBreaker.redStage", form.FastRedStage)
	if form.FastAutoTune {
		values.Set("fastBreaker.autoTune", "true")
	}
	values.Set("fastBreaker.yellowTokens", form.FastYellowTokens)
	values.Set("fastBreaker.redTokens", form.FastRedTokens)
	values.Set("fastBreaker.yellowTurns", form.FastYellowTurns)
	values.Set("fastBreaker.redTurns", form.FastRedTurns)
	values.Set("fastBreaker.spendBudget", form.FastSpendBudget)
	values.Set("presets", form.PresetsJSON)
	return values
}

func modelSection(body string) string {
	start := strings.Index(body, `id="model-config"`)
	if start == -1 {
		return ""
	}
	end := strings.Index(body[start:], "</form>")
	if end == -1 {
		return body[start:]
	}
	return body[start : start+end]
}

func TestConfigModelsStructuredSavePersists(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configFormHeaders(t, s, "/config/models", structuredModelValues(), loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("structured save status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved.", `value="zai/glm-5"`, `name="provider.p0.tools"`, `data-ui-list-up="true"`, `hx-swap-oob="true"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("save response is missing %q", want)
		}
	}
	if strings.Contains(body, `id="model-doc"`) {
		t.Fatal("save response still renders the raw JSON textarea")
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"zai/glm-5"}) {
		t.Fatalf("primary = %v", got)
	}
	proxy, ok := cfg.Providers["proxy"]
	if !ok || !proxy.SupportsJSONSchema() {
		t.Fatalf("providers = %+v", cfg.Providers)
	}
	if cfg.MaxTokensFor("zai/glm-5") != 128000 {
		t.Fatalf("cfg = %+v", cfg)
	}
	page := getConfig(t, s).Body.String()
	section := modelSection(page)
	if section == "" {
		t.Fatal("config page is missing the model form")
	}
	for _, want := range []string{`id="model-config-routing"`, `id="model-config-providers"`, `id="model-config-limits"`, `id="model-config-behavior"`, `id="model-config-advanced"`, `value="proxy"`} {
		if !strings.Contains(section, want) {
			t.Fatalf("model section is missing %q", want)
		}
	}
}

func TestConfigModelsStructuredErrorKeepsValues(t *testing.T) {
	s, store := newSettingsServer(t)
	form := structuredModelValues()
	form.Set("maxTokens.m0.value", "abc")
	resp := configFormHeaders(t, s, "/config/models", form, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"must be an integer", `value="zai/glm-5"`, `value="abc"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("error response is missing %q", want)
		}
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("invalid submission persisted: %s", doc)
	}
}

func TestConfigModelsReadOnlyClientGetsDisabledForm(t *testing.T) {
	s, _ := newSettingsServer(t)
	body := get(t, s, "/config", nil).Body.String()
	section := modelSection(body)
	if section == "" {
		t.Fatal("config page is missing the model form for a read-only client")
	}
	if !strings.Contains(section, "disabled") {
		t.Fatalf("read-only model form has no disabled inputs: %s", section)
	}
	if strings.Contains(section, "Save Model Config") {
		t.Fatal("read-only model form still offers a Save button")
	}
	if !strings.Contains(section, "Read-only for this client.") {
		t.Fatal("read-only model form is missing the read-only note")
	}
}

// TestConfigModelSaveIgnoresLegacyDriverRestart pins that the removed model
// driver no longer takes part in restart bookkeeping: the restart banner slot
// is still swapped out of band, but a save (even one posting the legacy
// `driver` field, or clearing it) never reports a pending restart.
func TestConfigModelSaveIgnoresLegacyDriverRestart(t *testing.T) {
	s, _ := newSettingsServer(t)
	for _, form := range []url.Values{
		{"driver": {"api"}},
		{"driver": {""}},
		structuredModelValues(),
	} {
		resp := configFormHeaders(t, s, "/config/models", form, loopbackAddr, map[string]string{"HX-Request": "true"})
		if resp.Code != http.StatusOK {
			t.Fatalf("save status = %d, want 200: %s", resp.Code, resp.Body.String())
		}
		body := resp.Body.String()
		if !strings.Contains(body, `id="restart-banner"`) || !strings.Contains(body, `hx-swap-oob="true"`) {
			t.Fatalf("save response is missing the OOB restart banner: %s", body)
		}
		for _, unwanted := range []string{"models.driver", "needs a restart"} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("save response still reports %q after removing the driver: %s", unwanted, body)
			}
		}
	}
	page := getConfig(t, s).Body.String()
	if !strings.Contains(page, `id="restart-banner" hidden`) {
		t.Fatal("config page does not render an empty restart banner")
	}
	if strings.Contains(page, "models.driver") {
		t.Fatal("config page still reports a pending models.driver restart")
	}
}

func TestConfigEffortOptionsKeepsStoredValue(t *testing.T) {
	selected := ""
	for _, option := range views.ConfigEffortOptions("max") {
		if option.Selected {
			selected = option.Value
		}
	}
	if selected != "max" {
		t.Fatalf("selected effort option = %q, want max", selected)
	}
}

func TestConfigSettingBoolSwitchShowsState(t *testing.T) {
	s, _ := newSettingsServer(t)
	block := settingBlock(getConfig(t, s).Body.String(), "fs.advertise")
	if block == "" {
		t.Fatal("config page is missing the fs.advertise field")
	}
	if strings.Contains(block, ">Advertise filesystem tools</span>") {
		t.Fatalf("bool field repeats its label in the switch title: %s", block)
	}
	if !strings.Contains(block, `data-ui-switch-state="true"`) {
		t.Fatalf("bool field is missing the switch state text: %s", block)
	}
}

func TestConfigSwitchDescription(t *testing.T) {
	if got := views.ConfigSwitchDescription(views.ConfigEntry{Value: "true"}); got != "Enabled" {
		t.Fatalf("description = %q, want Enabled", got)
	}
	if got := views.ConfigSwitchDescription(views.ConfigEntry{Value: "false"}); got != "Disabled" {
		t.Fatalf("description = %q, want Disabled", got)
	}
}

func invalidModelDoc() []byte {
	return []byte(`{"excludeProviders":["bad/provider"]}`)
}

func TestModelFormFromDocInvalidDocEntersRawMode(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	if !form.RawMode {
		t.Fatal("invalid doc did not switch the form to raw mode")
	}
	if form.Error == "" {
		t.Fatal("invalid doc did not report an error")
	}
	if !strings.Contains(form.RawDoc, "bad/provider") {
		t.Fatalf("raw doc = %q", form.RawDoc)
	}
	if len(form.Providers) != 0 || len(form.MaxTokens) != 0 {
		t.Fatalf("raw mode form carries structured values: %+v", form)
	}
}

func TestModelDocFromFormRejectsInvalidBase(t *testing.T) {
	doc, err := modelDocFromForm(invalidModelDoc(), url.Values{"driver": {"api"}})
	if err == nil {
		t.Fatalf("invalid base accepted: %s", doc)
	}
	if !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("error = %q, want it to explain the invalid base", err)
	}
}

func TestModelDocFromFormAcceptsEmptyBase(t *testing.T) {
	for _, base := range [][]byte{nil, []byte(""), []byte("  "), []byte("null"), []byte("{}")} {
		if _, err := modelDocFromForm(base, url.Values{"driver": {"api"}}); err != nil {
			t.Fatalf("base %q rejected: %v", base, err)
		}
	}
}

func renderModelSection(t *testing.T, form views.ConfigModelForm) string {
	t.Helper()
	var out strings.Builder
	if err := views.ConfigModelSection(form).Render(context.Background(), &out); err != nil {
		t.Fatalf("render model section: %v", err)
	}
	return out.String()
}

func TestConfigModelSectionRawModeRendersRecoveryEditor(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	form.Writable = true
	body := renderModelSection(t, form)
	for _, want := range []string{`name="doc"`, `id="model-doc-raw"`, "Fix the JSON below", "Save Model Config"} {
		if !strings.Contains(body, want) {
			t.Fatalf("raw mode section is missing %q: %s", want, body)
		}
	}
	for _, unwanted := range []string{`name="role.primary"`, `id="model-config-routing"`, `id="model-config-advanced"`, `name="driver"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("raw mode section still renders %q", unwanted)
		}
	}
	if !strings.Contains(body, "bad/provider") {
		t.Fatal("raw mode section does not carry the stored doc")
	}
}

func TestConfigModelSectionRawModeReadOnlyShowsPre(t *testing.T) {
	form := modelFormFromDoc(invalidModelDoc())
	form.Writable = false
	body := renderModelSection(t, form)
	if !strings.Contains(body, `<pre`) || !strings.Contains(body, "bad/provider") {
		t.Fatalf("read-only raw section does not render the doc: %s", body)
	}
	if strings.Contains(body, `name="doc"`) {
		t.Fatal("read-only raw section renders an editable textarea")
	}
	if !strings.Contains(body, "Read-only for this client.") {
		t.Fatal("read-only raw section is missing the read-only note")
	}
}

func TestConfigModelsRawSaveRejectsInvalidDoc(t *testing.T) {
	s, store := newSettingsServer(t)
	resp := configFormHeaders(t, s, "/config/models", url.Values{"doc": {string(invalidModelDoc())}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{`name="doc"`, `id="model-doc-raw"`, "bad/provider"} {
		if !strings.Contains(body, want) {
			t.Fatalf("failed raw save is missing %q: %s", want, body)
		}
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("invalid raw doc persisted: %s", doc)
	}
}

// TestConfigModelsTenantRejectsACPProvider pins the SaaS escape hatch: a
// tenant account must not be able to register an acp provider, because an acp
// provider names a local command to spawn. The raw JSON editor is the only
// surface that can express kind/command, so that is the path exercised here.
// The same document is accepted for the operator running the server.
func TestConfigModelsTenantRejectsACPProvider(t *testing.T) {
	acpDoc := `{"providers":{"acp-proxy":{"kind":"acp","command":"my-agent"}},"roles":{"primary":["acp-proxy/default"]}}`

	tenantServer, tenantStore, _ := newTenantServer(t, nil)
	rejected := configFormHeaders(t, tenantServer, "/config/models", url.Values{"doc": {acpDoc}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rejected.Code != http.StatusUnprocessableEntity {
		t.Fatalf("tenant acp save status = %d, want 422: %s", rejected.Code, rejected.Body.String())
	}
	body := rejected.Body.String()
	for _, want := range []string{"providers.acp-proxy", "acp providers are disabled in multi-tenant mode"} {
		if !strings.Contains(body, want) {
			t.Fatalf("tenant acp rejection is missing %q", want)
		}
	}
	doc, err := tenantStore.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc: %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("tenant acp provider was persisted: %s", doc)
	}

	operator, operatorStore := newSettingsServer(t)
	accepted := configFormHeaders(t, operator, "/config/models", url.Values{"doc": {acpDoc}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if accepted.Code != http.StatusOK {
		t.Fatalf("operator acp save status = %d, want 200: %s", accepted.Code, accepted.Body.String())
	}
	cfg, err := operatorStore.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	provider, ok := cfg.Providers["acp-proxy"]
	if !ok {
		t.Fatalf("operator acp provider missing: %+v", cfg.Providers)
	}
	if provider.TransportKind() != modelconfig.ProviderKindACP || provider.Command != "my-agent" {
		t.Fatalf("operator acp provider = %+v, want kind acp with command my-agent", provider)
	}
}

func TestConfigModelsRawSaveRepairsConfig(t *testing.T) {
	s, store := newSettingsServer(t)
	repaired := `{"preferences":["zai/glm-5"],"driver":"api"}`
	resp := configFormHeaders(t, s, "/config/models", url.Values{"doc": {repaired}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	for _, want := range []string{"Saved.", `name="role.primary"`, `value="zai/glm-5"`, `id="model-config-routing"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("repaired save is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, `id="model-doc-raw"`) {
		t.Fatal("repaired save still renders the raw editor")
	}
	if _, err := store.ModelConfig(); err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
}
