package spec_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestLoadWithoutFileHasNoPreferences(t *testing.T) {
	for _, dir := range []string{t.TempDir(), ""} {
		cfg, err := spec.LoadModelConfig(dir, nil)
		if err != nil {
			t.Fatalf("Load(%q) err = %v", dir, err)
		}
		if !reflect.DeepEqual(cfg, spec.ModelConfig{}) {
			t.Fatalf("Load(%q) = %+v, want no preferences: every role then uses the harness inventory order", dir, cfg)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() = %v", err)
		}
	}
}

func TestLoadFileReplacesOnlyItsKey(t *testing.T) {
	cases := []struct {
		name string
		file string
		want spec.ModelConfig
	}{
		{"canonical roles", `{"roles":{"scout":["zai/custom-flash"],"reviewer":["antigravity/gemini-x","zai/glm-5.4"]}}`, spec.ModelConfig{Roles: map[spec.Role][]string{
			spec.Scout:    {"zai/custom-flash"},
			spec.Reviewer: {"antigravity/gemini-x", "zai/glm-5.4"},
		}}},
		{"preferences migrate to primary", `{"preferences":[]}`, spec.ModelConfig{}},
		{"excludeProviders", `{"excludeProviders":["cloudflare-workers-ai"]}`, spec.ModelConfig{ExcludeProviders: []string{"cloudflare-workers-ai"}}},
		{"empty lists mean inventory order", `{"roles":{"primary":[],"scout":[],"reviewer":[],"implementer":[],"compactor":[]}}`, spec.ModelConfig{Roles: map[spec.Role][]string{
			spec.Primary:     {},
			spec.Scout:       {},
			spec.Reviewer:    {},
			spec.Implementer: {},
			spec.Compactor:   {},
		}}},
		{"a second role leaves the others alone", `{"roles":{"scout":["zai/custom-flash"],"reviewer":["zai/glm-5.4"]}}`, spec.ModelConfig{Roles: map[spec.Role][]string{
			spec.Scout:    {"zai/custom-flash"},
			spec.Reviewer: {"zai/glm-5.4"},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file)
			cfg, err := spec.LoadModelConfig(dir, nil)
			if err != nil {
				t.Fatalf("Load err = %v", err)
			}
			if !reflect.DeepEqual(cfg, tc.want) {
				t.Fatalf("Load = %+v\nwant %+v", cfg, tc.want)
			}
		})
	}
}

func TestMaxTokens(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"maxTokens":{"provider/a":4000}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil || cfg.MaxTokensFor("provider/a") != 4000 {
		t.Fatalf("file limits = %v, %v", cfg.MaxTokens, err)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"maxTokens":{"provider/b":8000}}`))
	// Layers merge per key: the override adds provider/b and keeps provider/a.
	if err != nil || cfg.MaxTokensFor("provider/a") != 4000 || cfg.MaxTokensFor("provider/b") != 8000 {
		t.Fatalf("override limits = %v, %v", cfg.MaxTokens, err)
	}
	for _, raw := range []string{`{"maxTokens":{"/a":1}}`, `{"maxTokens":{"p/":1}}`, `{"maxTokens":{"p/a":0}}`, `{"maxTokens":{"p/a":-1}}`, `{"maxTokens":{},"other":1}`} {
		if _, err := spec.LoadModelConfig(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestLoadEmptyObjectAndNullsKeepEveryRoleUnset(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"roles":{"scout":["zai/custom-flash"]}}`)
	cfg, err := spec.LoadModelConfig(dir, json.RawMessage(`{"roles":null}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if want := (spec.ModelConfig{Roles: map[spec.Role][]string{spec.Scout: {"zai/custom-flash"}}}); !reflect.DeepEqual(cfg, want) {
		t.Fatalf("a null override must keep the file value: %+v, want %+v", cfg, want)
	}
	cfg, err = spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if !reflect.DeepEqual(cfg, spec.ModelConfig{Roles: map[spec.Role][]string{spec.Scout: {"zai/custom-flash"}}}) {
		t.Fatalf("an absent key must stay unset: %+v", cfg)
	}
}

func TestLoadUnknownRoles(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{"unknown role", `{"roles":{"research":["zai/a"]}}`, `roles: "research": unknown role`},
		{"unknown role uppercase", `{"roles":{"BOSS":["zai/a"]}}`, `roles: "BOSS": unknown role`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file)
			_, err := spec.LoadModelConfig(dir, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoadRejectsAntigravityForScoutAndCompactor(t *testing.T) {
	for _, body := range []string{
		`{"roles":{"scout":["antigravity/gemini-x"]}}`,
		`{"roles":{"compactor":["antigravity/gemini-x"]}}`,
	} {
		dir := t.TempDir()
		writeFile(t, dir, body)
		_, err := spec.LoadModelConfig(dir, nil)
		if err == nil || !strings.Contains(err.Error(), `antigravity models are not allowed`) {
			t.Fatalf("Load(%s) err = %v", body, err)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		override string
		wantErr  string
	}{
		{"unknown top-level field in the file", `{"bogus":1}`, "", `workflow-models.json: json: unknown field "bogus"`},
		{"removed top-level key in the file", `{"scouts":[]}`, "", `workflow-models.json: json: unknown field "scouts"`},
		{"unknown field in the override", "", `{"bogus":1}`, `models: json: unknown field "bogus"`},
		{"a scout entry is a key, not an object", `{"roles":{"scout":[{"alias":"x","model":"zai/a"}]}}`, "", `workflow-models.json: json: cannot unmarshal object`},
		{"a role chain is not a string", `{"roles":{"scout":"glm"}}`, "", `workflow-models.json: json: cannot unmarshal string`},
		{"scout key without an id", `{"roles":{"scout":["zai/"]}}`, "", `workflow-models.json: roles.scout: "zai/": must be provider/id`},
		{"duplicate scout", `{"roles":{"scout":["zai/a","zai/a"]}}`, "", `workflow-models.json: roles.scout: "zai/a": duplicate entry`},
		{"duplicate preference", `{"preferences":["zai/a","zai/b","zai/a"]}`, "", `workflow-models.json: roles.primary: "zai/a": duplicate entry`},
		{"excluded provider empty", `{"excludeProviders":[""]}`, "", `workflow-models.json: excludeProviders: ""`},
		{"excluded provider has a slash", `{"excludeProviders":["a/b"]}`, "", `workflow-models.json: excludeProviders: "a/b"`},
		{"excluded provider has whitespace", `{"excludeProviders":["a b"]}`, "", `workflow-models.json: excludeProviders: "a b"`},
		{"excluded provider tab", `{"excludeProviders":["zai","a\tb"]}`, "", `workflow-models.json: excludeProviders: "a\tb"`},
		{"malformed file", `{"roles":{"scout":[}`, "", `workflow-models.json: invalid character '}' looking for beginning of value`},
		{"truncated file", `{"roles":{"scout":[`, "", `workflow-models.json: empty or incomplete JSON`},
		{"array file", `[]`, "", `workflow-models.json: json: cannot unmarshal array`},
		{"string file", `"glm"`, "", `workflow-models.json: json: cannot unmarshal string`},
		{"trailing data in the file", `{} {}`, "", `workflow-models.json: unexpected data after the JSON object`},
		{"validation error in the override", "", `{"roles":{"reviewer":["zai/"]}}`, `models: roles.reviewer: "zai/": must be provider/id`},
		{"malformed override", "", `{"roles":{"scout":`, `models: empty or incomplete JSON`},
		{"syntax error in the override", "", `{"roles":{"scout": [}`, `models: invalid character '}'`},
		{"the override layer names validation errors", `{"roles":{"reviewer":["zai/glm-5.4"]}}`, `{"roles":{"implementer":["glm/"]}}`, `models: roles.implementer: "glm/": must be provider/id`},
		{"a null override leaves the file as the subject", `{"roles":{"reviewer":["glm-5.4/"]}}`, `null`, `workflow-models.json: roles.reviewer: "glm-5.4/": must be provider/id`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				writeFile(t, dir, tc.file)
			}
			_, err := spec.LoadModelConfig(dir, json.RawMessage(tc.override))
			if err == nil {
				t.Fatalf("Load(file %q, override %q) succeeded, want an error containing %q", tc.file, tc.override, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load(file %q, override %q) err = %q, want it to contain %q", tc.file, tc.override, err, tc.wantErr)
			}
		})
	}
}

func TestExcludeProvidersAllowsExcludedRolesAndDecider(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"excludeProviders":["cloudflare-workers-ai","antigravity"],"roles":{"implementer":["cloudflare-workers-ai/@cf/meta/llama-3.3-70b","antigravity/gemini-x"]},"router":{"enabled":true,"decider":"cloudflare-workers-ai/@cf/cloudflare/clef-flash","deciderMode":"classify"}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	for _, provider := range []string{"cloudflare-workers-ai", "antigravity"} {
		if !cfg.Excluded(provider) {
			t.Fatalf("Excluded(%q) = false", provider)
		}
	}
	if cfg.Excluded("cloudflare") || !cfg.ExcludedKey("cloudflare-workers-ai/@cf/cloudflare/clef-flash") || !cfg.ExcludedKey(spec.AntigravityKey("gemini-x")) || cfg.ExcludedKey("zai/glm-5.4") {
		t.Fatalf("ExcludedKey returned unexpected results")
	}
}

func TestLoadEmptyFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "")
	_, err := spec.LoadModelConfig(dir, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "workflow-models.json: ") {
		t.Fatalf("Load with an empty file err = %v, want a workflow-models.json: error", err)
	}
}

func TestLoadFileReadError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(spec.ModelConfigPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := spec.LoadModelConfig(dir, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "workflow-models.json:") {
		t.Fatalf("Load with an unreadable file err = %v, want a workflow-models.json: error", err)
	}
}

func TestJoinOr(t *testing.T) {
	cases := map[string][]string{
		"":           {},
		"a":          {"a"},
		"a or b":     {"a", "b"},
		"a, b, or c": {"a", "b", "c"},
	}
	for want, items := range cases {
		if got := spec.JoinOr(items); got != want {
			t.Errorf("JoinOr(%q) = %q, want %q", items, got, want)
		}
	}
}

func writeFile(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(spec.ModelConfigPath(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShellGuardConfigDefaultsAndValidation(t *testing.T) {
	for _, cfg := range []spec.ModelConfig{{}, {ShellGuard: &spec.ShellGuard{}}} {
		if got := cfg.ShellGuardConfig(); got.Mode != spec.GateWarn {
			t.Fatalf("ShellGuardConfig() = %+v, want warn", got)
		}
	}
	dir := t.TempDir()
	for _, mode := range []string{spec.GateStrict, spec.GateWarn, spec.GateOff} {
		cfg, err := spec.LoadModelConfig(dir, json.RawMessage(`{"shellGuard":{"mode":"`+mode+`"}}`))
		if err != nil {
			t.Fatalf("Load(%q) err = %v", mode, err)
		}
		if got := cfg.ShellGuardConfig().Mode; got != mode {
			t.Fatalf("ShellGuardConfig().Mode = %q, want %q", got, mode)
		}
	}
	writeFile(t, dir, `{"shellGuard":{"mode":"strict"}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ShellGuardConfig().Mode; got != spec.GateStrict {
		t.Fatalf("file mode = %q, want strict", got)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"shellGuard":{"mode":"off"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ShellGuardConfig().Mode; got != spec.GateOff {
		t.Fatalf("merged mode = %q, want off", got)
	}
	for _, raw := range []string{
		`{"shellGuard":{"mode":"sometimes"}}`,
		`{"shellGuard":{"unknown":true}}`,
	} {
		if _, err := spec.LoadModelConfig(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestHindsightConfigDefaultsAndValidation(t *testing.T) {
	for _, cfg := range []spec.ModelConfig{{}, {Hindsight: &spec.Hindsight{}}} {
		if got := cfg.HindsightConfig(); got.Mode != spec.GateWarn {
			t.Fatalf("HindsightConfig() = %+v, want warn", got)
		}
	}
	dir := t.TempDir()
	for _, mode := range []string{spec.GateWarn, spec.GateOff} {
		cfg, err := spec.LoadModelConfig(dir, json.RawMessage(`{"hindsight":{"mode":"`+mode+`"}}`))
		if err != nil {
			t.Fatalf("Load(%q) err = %v", mode, err)
		}
		if got := cfg.HindsightConfig().Mode; got != mode {
			t.Fatalf("HindsightConfig().Mode = %q, want %q", got, mode)
		}
	}
	writeFile(t, dir, `{"hindsight":{"mode":"off"}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.HindsightConfig().Mode; got != spec.GateOff {
		t.Fatalf("file mode = %q, want off", got)
	}
	if _, err := spec.LoadModelConfig(dir, json.RawMessage(`{"hindsight":{"mode":"strict"}}`)); err == nil {
		t.Fatal("accepted strict hindsight mode, want validation error")
	}
}

func TestFastBreakerConfigDefaultsOverridesAndClamping(t *testing.T) {
	got := (spec.ModelConfig{}).FastBreakerConfig()
	want := spec.FastBreaker{Mode: spec.FastEnforce, RedStage: spec.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}
	if got != want {
		t.Fatalf("FastBreakerConfig defaults = %+v, want %+v", got, want)
	}
	cases := []struct {
		body string
		want spec.FastBreaker
	}{
		{`{"fastBreaker":{"mode":"warn","yellowTokens":1000,"redTokens":2000,"yellowTurns":5,"redTurns":8,"spendBudget":9000}}`, spec.FastBreaker{Mode: spec.GateWarn, RedStage: spec.FastStageDesign, YellowTokens: 1000, RedTokens: 2000, YellowTurns: 5, RedTurns: 8, SpendBudget: 9000}},
		{`{"fastBreaker":{"mode":"off"}}`, spec.FastBreaker{Mode: spec.GateOff, RedStage: spec.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}},
		{`{"fastBreaker":{"yellowTokens":5000,"redTokens":1000,"yellowTurns":10,"redTurns":4}}`, spec.FastBreaker{Mode: spec.FastEnforce, RedStage: spec.FastStageDesign, YellowTokens: 5000, RedTokens: 5000, YellowTurns: 10, RedTurns: 10, SpendBudget: 50000}},
		{`{"fastBreaker":{"yellowTurns":5}}`, spec.FastBreaker{Mode: spec.FastEnforce, RedStage: spec.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 5, RedTurns: 10, SpendBudget: 320000}},
		{`{"fastBreaker":{"redStage":"plan"}}`, spec.FastBreaker{Mode: spec.FastEnforce, RedStage: spec.FastStagePlan, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}},
		{`{"fastBreaker":{"yellowTokens":0,"redTokens":-1,"yellowTurns":0,"redTurns":-2,"spendBudget":-3}}`, want},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeFile(t, dir, tc.body)
		cfg, err := spec.LoadModelConfig(dir, nil)
		if err != nil {
			t.Fatalf("Load(%s) err = %v", tc.body, err)
		}
		if got := cfg.FastBreakerConfig(); got != tc.want {
			t.Fatalf("FastBreakerConfig(%s) = %+v, want %+v", tc.body, got, tc.want)
		}
	}
	for _, raw := range []string{
		`{"fastBreaker":{"mode":"sometimes"}}`,
		`{"fastBreaker":{"redStage":"execute"}}`,
		`{"fastBreaker":{"unknown":true}}`,
	} {
		if _, err := spec.LoadModelConfig(t.TempDir(), json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestContextWindows(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"contextWindows":{"provider/a":200000}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil || cfg.ContextWindowFor("provider/a") != 200000 {
		t.Fatalf("file windows = %v, %v", cfg.ContextWindows, err)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"contextWindows":{"provider/b":128000}}`))
	if err != nil || cfg.ContextWindowFor("provider/a") != 200000 || cfg.ContextWindowFor("provider/b") != 128000 {
		t.Fatalf("override windows = %v, %v", cfg.ContextWindows, err)
	}
	for _, raw := range []string{`{"contextWindows":{"/a":1}}`, `{"contextWindows":{"p/":1}}`, `{"contextWindows":{"p/a":0}}`, `{"contextWindows":{"p/a":-1}}`, `{"contextWindows":{},"other":1}`} {
		if _, err := spec.LoadModelConfig(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestEvidenceConfigDefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.EvidenceConfig()
	if got.Enabled == nil || !*got.Enabled || got.Gate != spec.GateWarn || got.PreExecuteChecks == nil || !*got.PreExecuteChecks {
		t.Fatalf("evidence defaults = %+v", got)
	}
	writeFile(t, dir, `{"evidence":{"enabled":false,"gate":"strict","coverage":true,"precise":true,"maxCheckMs":1000,"preExecuteChecks":false}}`)
	cfg, err = spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got = cfg.EvidenceConfig()
	if got.Enabled == nil || *got.Enabled || got.Gate != spec.GateStrict || !got.Coverage || !got.Precise || got.MaxCheckMS != 1000 || got.PreExecuteChecks == nil || *got.PreExecuteChecks {
		t.Fatalf("evidence override = %+v", got)
	}
	for _, raw := range []string{
		`{"evidence":{"gate":"sometimes"}}`,
		`{"evidence":{"maxCheckMs":-1}}`,
		`{"evidence":{"unknown":true}}`,
	} {
		if _, err := spec.LoadModelConfig(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestSpecs(t *testing.T) {
	for _, tt := range []struct {
		r           spec.Role
		stage       spec.StageID
		antigravity bool
		replaceable bool
	}{
		{spec.Primary, "", true, true},
		{spec.Scout, spec.StageDiscover, false, true},
		{spec.Reviewer, spec.StageReview, true, true},
		{spec.Implementer, spec.StageImplement, true, false},
		{spec.Compactor, "", false, true},
		{spec.Classifier, "", false, true},
	} {
		got := tt.r.Spec()
		if got.Role != tt.r || got.Stage != tt.stage || got.Antigravity != tt.antigravity || got.Replaceable != tt.replaceable {
			t.Errorf("%s.Spec() = %+v", tt.r, got)
		}
	}
	if got := (spec.Role("bogus")).Spec(); got.Role != "bogus" || got.Stage != "" || got.Antigravity || got.Replaceable {
		t.Errorf("unknown Spec() = %+v", got)
	}
}

func TestScopeConfigDefaults(t *testing.T) {
	if got := (spec.ModelConfig{}).ScopeConfig(); got != (spec.ScopeConfig{Mode: spec.ScopeWarn, EveryTurns: 3}) {
		t.Fatalf("ScopeConfig = %+v", got)
	}
	cfg, err := spec.ParseModelConfig([]byte(`{"scope":{"mode":"enforce","everyTurns":5}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeConfig(); got != (spec.ScopeConfig{Mode: spec.ScopeEnforce, EveryTurns: 5}) {
		t.Fatalf("ScopeConfig = %+v", got)
	}
}

func TestParseRejectsBadDocuments(t *testing.T) {
	cases := []struct{ doc, want string }{
		{`{"bogus":1}`, `settings: json: unknown field "bogus"`},
		{`{"roles":{"research":["zai/a"]}}`, `settings: roles: "research": unknown role`},
		{`{`, `settings: empty or incomplete JSON`},
		{`{} {}`, `settings: unexpected data after the JSON object`},
	}
	for _, tc := range cases {
		_, err := spec.ParseModelConfig([]byte(tc.doc), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%s) err = %v, want %q", tc.doc, err, tc.want)
		}
	}
	_, err := spec.ParseModelConfig(nil, json.RawMessage(`{"bogus":1}`))
	if err == nil || !strings.Contains(err.Error(), `models: json: unknown field "bogus"`) {
		t.Errorf("Parse with a bad override err = %v", err)
	}
}

func TestProviderValidation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		providers map[string]spec.Provider
		want      string
	}{
		{"valid", map[string]spec.Provider{"x": {BaseURL: "https://example.test/v1", APIKeyEnv: "X_KEY", Tools: spec.BoolPtr(true)}}, ""},
		{"bad scheme", map[string]spec.Provider{"x": {BaseURL: "ftp://example.test/v1"}}, "scheme \"ftp\" is not http or https"},
		{"no host", map[string]spec.Provider{"x": {BaseURL: "https:///v1"}}, "must name a host"},
		{"bad env", map[string]spec.Provider{"x": {APIKeyEnv: "not a name"}}, "is not an environment variable name"},
		{"slash in name", map[string]spec.Provider{"a/b": {}}, "must not contain a path separator"},
		{"blank name", map[string]spec.Provider{" ": {}}, "must not contain whitespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (spec.ModelConfig{Providers: tc.providers}).Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProviderConfigRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","unknown":true}}}`)
	_, err := spec.LoadModelConfig(dir, nil)
	if err == nil {
		t.Fatal("Load accepted an unknown provider field")
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("err = %v", err)
	}
}

func TestGooglePresetGuidance(t *testing.T) {
	var cfg spec.ModelConfig
	for _, tc := range []struct{ provider, id string }{
		{"antigravity", "gemini-4-neon-high"},
		{"google", "gemini-2.5-pro"},
	} {
		preset := cfg.PresetFor(tc.provider, tc.id)
		if preset.Name != "google" {
			t.Fatalf("%s/%s preset = %q, want google", tc.provider, tc.id, preset.Name)
		}
		lines := strings.Join(preset.KickoffExtra, "\n")
		for _, want := range []string{"workflow_handoff", "never wait for user approval"} {
			if !strings.Contains(lines, want) {
				t.Fatalf("%s/%s google preset lacks %q: %q", tc.provider, tc.id, want, preset.KickoffExtra)
			}
		}
	}
}

func TestPresetLayers(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"presets":[{"name":"deepseek","nudge":"retry {stage}","maxNudges":0}]}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.PresetFor("relay", "deepseek-v3")
	if p.LenientArgs || p.Nudges() != 0 || p.NudgeText("Plan") != "retry Plan" {
		t.Fatal(p)
	}
	cfg, err = spec.LoadModelConfig(dir, []byte(`{"presets":[{"name":"first","match":["*"]},{"name":"claude","match":["*"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p = cfg.PresetFor("deepseek", "r1")
	if len(cfg.Presets) != 2 || p.Name != "first" || p.Nudges() != 2 || cfg.PresetFor("", "").Name != "claude" {
		t.Fatal(cfg, p)
	}
	if got := p.NudgeText("Plan"); got != "The Plan stage is not finished. Continue autonomously; do not wait for the operator. When done, call workflow_handoff with outcome advance, done, or blocked as the stage contract defines." {
		t.Fatal(got)
	}
}

func TestInvalidPresets(t *testing.T) {
	line := `"` + strings.Repeat("a", 1000) + `"`
	for _, body := range []string{`{"name":"x","match":["a"],"bogus":1}`, `{"name":"claude"},{"name":"claude"}`, `{"name":"x"}`, `{"name":"claude","match":[""]}`, `{"name":"claude","maxNudges":6}`, `{"name":"claude","maxNudges":-1}`, `{"name":"claude","kickoffExtra":["` + strings.Repeat("x", 1001) + `"]}`, `{"name":"claude","kickoffExtra":[` + strings.Repeat(line+",", 4) + line + `]}`, `{"name":"claude","intentVerbs":["Bad verb"]}`} {
		_, err := spec.LoadModelConfig("", []byte(`{"presets":[`+body+`]}`))
		if err == nil || !strings.Contains(err.Error(), "presets:") {
			t.Errorf("expected preset error, got %v", err)
		}
	}
}

func TestSplitEffort(t *testing.T) {
	cases := []struct{ key, base, effort string }{
		{"zai/glm-5.4:high", "zai/glm-5.4", "high"},
		{"antigravity/gemini-4-neon:none", "antigravity/gemini-4-neon", "none"},
		{"ollama/qwen3:32b", "ollama/qwen3:32b", ""},
		{"ollama/qwen3:32b:low", "ollama/qwen3:32b", "low"},
		{"zai/glm-5.4", "zai/glm-5.4", ""},
		{":high", ":high", ""},
	}
	for _, c := range cases {
		if base, effort := spec.SplitEffort(c.key); base != c.base || effort != c.effort {
			t.Errorf("SplitEffort(%q) = %q, %q; want %q, %q", c.key, base, effort, c.base, c.effort)
		}
	}
	if got := spec.WithEffort("zai/glm-5.4:low", "max"); got != "zai/glm-5.4:max" {
		t.Errorf("WithEffort replaced = %q", got)
	}
	if got := spec.WithEffort("zai/glm-5.4:low", ""); got != "zai/glm-5.4" {
		t.Errorf("WithEffort cleared = %q", got)
	}
}

func TestLimitsIgnoreTheEffort(t *testing.T) {
	cfg := spec.ModelConfig{MaxTokens: map[string]int{"zai/glm-5.4": 4096}, ContextWindows: map[string]int{"zai/glm-5.4": 200000}}
	if cfg.MaxTokensFor("zai/glm-5.4:high") != 4096 || cfg.ContextWindowFor("zai/glm-5.4:high") != 200000 {
		t.Fatal("an entry with an effort lost its model's limits")
	}
	if !(spec.Model{Provider: "zai", ID: "glm-5.4"}).Matches("glm-5.4:xhigh") {
		t.Fatal("an entry with an effort does not match its model")
	}
}
