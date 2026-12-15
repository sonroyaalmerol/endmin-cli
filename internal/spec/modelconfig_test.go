package spec_test

import (
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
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

func TestConfigJSONHoldsOnlyRolesAndScope(t *testing.T) {
	cfg := spec.ModelConfig{
		Roles: map[spec.Role][]string{
			spec.Primary:  {"zai/glm-5.4"},
			spec.Scout:    {"zai/glm-5.3-flash"},
			spec.Reviewer: {"antigravity/gemini-x", "zai/glm-5.4"},
		},
		Scope: &spec.ScopeConfig{Mode: spec.ScopeWarn, EveryTurns: 3},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"preferences", "router", "alias", "label", "providerLabel", "tiers", "provider", "original", "alternate", "model\"", "stages"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("the policy file must not carry %q: %s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), `"roles":`) || !strings.Contains(string(raw), `"scope":`) {
		t.Fatalf("json lacks the new schema: %s", raw)
	}
	if raw, err := json.Marshal(spec.ModelConfig{}); err != nil || string(raw) != `{}` {
		t.Fatalf("empty json = %s (%v)", raw, err)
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

func TestLoadOverrideBeatsFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"roles":{"scout":["zai/file-flash"],"reviewer":["zai/glm-5.4"]},"excludeProviders":["cloudflare-workers-ai"]}`)
	override := json.RawMessage(`{"roles":{"scout":["opencode-go/custom-go"]},"excludeProviders":["zai"]}`)
	cfg, err := spec.LoadModelConfig(dir, override)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	want := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Scout:    {"opencode-go/custom-go"},
		spec.Reviewer: {"zai/glm-5.4"},
	}, ExcludeProviders: []string{"cloudflare-workers-ai", "zai"}}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load = %+v\nwant %+v", cfg, want)
	}

	withoutDir, err := spec.LoadModelConfig("", override)
	if err != nil {
		t.Fatalf("Load without agentDir err = %v", err)
	}
	if want := (spec.ModelConfig{Roles: map[spec.Role][]string{spec.Scout: {"opencode-go/custom-go"}}, ExcludeProviders: []string{"zai"}}); !reflect.DeepEqual(withoutDir, want) {
		t.Fatalf("Load without agentDir = %+v\nwant %+v", withoutDir, want)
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

func TestLoadSkipsBlankOverride(t *testing.T) {
	for _, raw := range []string{"", "null", "   ", "\nnull\r\n"} {
		cfg, err := spec.LoadModelConfig(t.TempDir(), json.RawMessage(raw))
		if err != nil {
			t.Fatalf("Load(override %q) err = %v", raw, err)
		}
		if !reflect.DeepEqual(cfg, spec.ModelConfig{}) {
			t.Fatalf("Load(override %q) = %+v, want no preferences", raw, cfg)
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

func TestLoadAcceptsCanonicalRoleKeys(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"roles":{"scout":["openai/x"],"reviewer":["antigravity/gemini-x"]}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got, want := cfg.Chain(spec.Scout), []string{"openai/x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Chain(scout) = %q, want %q", got, want)
	}
}

func TestExcludeProvidersAllowsExcludedRolesAndDecider(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"excludeProviders":["cloudflare-workers-ai","antigravity"],"roles":{"implementer":["cloudflare-workers-ai/@cf/cloudflare/clef-flash","antigravity/gemini-x"]},"router":{"enabled":true,"decider":"cloudflare-workers-ai/@cf/cloudflare/clef-flash","deciderMode":"classify"}}`)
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

func TestLoadToleratesLegacyRouterKeys(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"router":{"enabled":true,"decider":"zai/glm-5.4"},"decider":"zai/glm-5.4","preferences":["zai/glm-5.4"]}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("legacy keys must be tolerated: %v", err)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"zai/glm-5.4"}) {
		t.Fatalf("primary = %v", got)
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

func TestPath(t *testing.T) {
	if got := spec.ModelConfigPath(filepath.Join("agent", "dir")); got != filepath.Join("agent", "dir", "workflow-models.json") {
		t.Fatalf("Path = %q", got)
	}
	if spec.ModelConfigFileName != "workflow-models.json" {
		t.Fatalf("FileName = %q", spec.ModelConfigFileName)
	}
}

func TestAntigravityKeys(t *testing.T) {
	if got := spec.AntigravityKey("gemini-x"); got != "antigravity/gemini-x" {
		t.Fatalf("AntigravityKey = %q", got)
	}
	if got := spec.AntigravityID("antigravity/gemini-x"); got != "gemini-x" {
		t.Fatalf("AntigravityID = %q", got)
	}
	if got := spec.AntigravityID("zai/glm-5.4"); got != "zai/glm-5.4" {
		t.Fatalf("AntigravityID of a worker key must leave it alone: %q", got)
	}
	for _, key := range []string{"antigravity/gemini-x", "antigravity/anything"} {
		if !spec.IsAntigravity(key) {
			t.Fatalf("IsAntigravity(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"zai/glm-5.4", "antigravity-fork/x", "antigravity", "", "/x"} {
		if spec.IsAntigravity(key) {
			t.Fatalf("IsAntigravity(%q) = true, want false", key)
		}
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

func TestApplyNarrowsWithoutSubstituting(t *testing.T) {
	equal := reflect.DeepEqual
	keys, stale := spec.ApplyModelPrefs([]string{"zai/gone", "zai/a", "opencode-go/gone"}, []string{"opencode-go/x", "zai/a", "zai/b"})
	if !equal(keys, []string{"zai/a"}) || !equal(stale, []string{"zai/gone", "opencode-go/gone"}) {
		t.Fatalf("Apply = (%q, %q), want only the listed preference and both stale ones reported", keys, stale)
	}
	keys, stale = spec.ApplyModelPrefs(nil, []string{"a", "b"})
	if !equal(keys, []string{"a", "b"}) || stale != nil {
		t.Fatalf("Apply without preferences = (%q, %q), want the inventory order", keys, stale)
	}
	keys, stale = spec.ApplyModelPrefs([]string{"zai/gone"}, nil)
	if keys != nil || !equal(stale, []string{"zai/gone"}) {
		t.Fatalf("Apply against an empty inventory = (%q, %q), want nothing substituted", keys, stale)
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

func TestFastBreakerAutoTuneParseAndOverrides(t *testing.T) {
	if got := (spec.ModelConfig{}).FastBreakerConfig().AutoTune; got {
		t.Fatalf("FastBreakerConfig().AutoTune = %v, want false", got)
	}
	cfg, err := spec.LoadModelConfig(t.TempDir(), json.RawMessage(`{"fastBreaker":{"autoTune":true,"yellowTokens":1000}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.FastBreakerConfig().AutoTune {
		t.Fatalf("FastBreakerConfig().AutoTune = false, want true")
	}
	overrides := cfg.FastBreakerOverrides()
	if !overrides.AutoTune || overrides.YellowTokens != 1000 || overrides.RedTokens != 0 || overrides.YellowTurns != 0 || overrides.RedTurns != 0 || overrides.SpendBudget != 0 {
		t.Fatalf("FastBreakerOverrides() = %+v, want only the explicit fields", overrides)
	}
	if got := (spec.ModelConfig{}).FastBreakerOverrides(); got != (spec.FastBreaker{}) {
		t.Fatalf("FastBreakerOverrides() without a block = %+v, want zero", got)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"autoTune":true`) {
		t.Fatalf("json = %s, want autoTune", raw)
	}
}

func TestFastBreakerConfigLayeredOverride(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"fastBreaker":{"mode":"warn","yellowTokens":1000}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != spec.GateWarn || got.YellowTokens != 1000 {
		t.Fatalf("file FastBreakerConfig = %+v, want warn/1000", got)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"fastBreaker":{"yellowTokens":2000}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != spec.FastEnforce || got.YellowTokens != 2000 {
		t.Fatalf("override FastBreakerConfig = %+v, want enforce/2000", got)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"fastBreaker":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != spec.GateWarn || got.YellowTokens != 1000 {
		t.Fatalf("a null override must keep the file value: %+v", got)
	}
}

func TestSkillsConfigDefaultsAndClamping(t *testing.T) {
	got := (spec.ModelConfig{}).SkillsConfig()
	if got.Mode != spec.SkillsAuto || got.Max != 5 {
		t.Fatalf("SkillsConfig defaults = %+v, want auto with 5", got)
	}
	cases := []struct {
		body string
		mode string
		max  int
	}{
		{`{"skills":{"mode":"lexical","max":8}}`, spec.SkillsLexical, 8},
		{`{"skills":{"mode":"off"}}`, spec.SkillsOff, 5},
		{`{"skills":{"max":10}}`, spec.SkillsAuto, 10},
		{`{"skills":{"max":99}}`, spec.SkillsAuto, 10},
		{`{"skills":{"max":-4}}`, spec.SkillsAuto, 1},
		{`{"skills":{"max":0}}`, spec.SkillsAuto, 5},
		{`{}`, spec.SkillsAuto, 5},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeFile(t, dir, tc.body)
		cfg, err := spec.LoadModelConfig(dir, nil)
		if err != nil {
			t.Fatalf("Load(%s) err = %v", tc.body, err)
		}
		if got := cfg.SkillsConfig(); got.Mode != tc.mode || got.Max != tc.max {
			t.Fatalf("SkillsConfig(%s) = %+v, want %s/%d", tc.body, got, tc.mode, tc.max)
		}
	}
}

func TestSkillsConfigLayeredOverride(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"skills":{"mode":"lexical","max":8}}`)
	cfg, err := spec.LoadModelConfig(dir, json.RawMessage(`{"skills":{"max":3}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != spec.SkillsAuto || got.Max != 3 {
		t.Fatalf("SkillsConfig after override = %+v, want auto/3", got)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"skills":{"mode":"off","max":2}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != spec.SkillsOff || got.Max != 2 {
		t.Fatalf("SkillsConfig after full override = %+v, want off/2", got)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"skills":null}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != spec.SkillsLexical || got.Max != 8 {
		t.Fatalf("a null override must keep the file value: %+v", got)
	}
}

func TestSkillsConfigRejectsUnknownMode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"skills":{"mode":"bogus"}}`)
	_, err := spec.LoadModelConfig(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "skills:") {
		t.Fatalf("Load err = %v, want a skills error", err)
	}
	writeFile(t, dir, `{"skills":{"mode":"auto"}}`)
	if _, err := spec.LoadModelConfig(dir, nil); err != nil {
		t.Fatalf("Load(auto) err = %v", err)
	}
	if _, err := spec.LoadModelConfig(t.TempDir(), json.RawMessage(`{"skills":{"mode":"nope"}}`)); err == nil {
		t.Fatalf("an unknown override mode must fail")
	}
}

func TestLoadDriverAndPrimary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"driver":"acp","roles":{"primary":["zai/glm-5.4","cloudflare-workers-ai/@cf/cloudflare/clef-flash"]}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	// The deprecated driver key stays decodable but selects nothing: models
	// name their provider, and a bare id means an Antigravity model.
	want := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Primary: {"zai/glm-5.4", "cloudflare-workers-ai/@cf/cloudflare/clef-flash"}}}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load = %+v\nwant %+v", cfg, want)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"driver":"api","roles":{"primary":[]}}`))
	if err != nil {
		t.Fatalf("Load override err = %v", err)
	}
	if want := (spec.ModelConfig{Roles: map[spec.Role][]string{spec.Primary: {}}}); !reflect.DeepEqual(cfg, want) {
		t.Fatalf("override = %+v\nwant %+v", cfg, want)
	}
	cfg, err = spec.LoadModelConfig(dir, json.RawMessage(`{"driver":null,"roles":null}`))
	if err != nil {
		t.Fatalf("Load null override err = %v", err)
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("a null override must keep the file value: %+v, want %+v", cfg, want)
	}
	if raw, err := json.Marshal(spec.ModelConfig{Roles: map[spec.Role][]string{spec.Primary: {"zai/a"}}}); err != nil || !strings.Contains(string(raw), `"primary":["zai/a"]`) {
		t.Fatalf("json = %s (%v)", raw, err)
	}
	if raw, err := json.Marshal(spec.ModelConfig{}); err != nil || string(raw) != `{}` {
		t.Fatalf("a config with no driver marshals as {}: %s (%v)", raw, err)
	}
}

func TestBareModelKeysBecomeAntigravity(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"driver":"api","roles":{"primary":["gemini-4-neon-high"],"reviewer":["zai/glm-5"]},"stages":{"research":["gemini-4-carbon"]}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("a legacy bare id must load: %v", err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 1 || got[0] != "antigravity/gemini-4-neon-high" {
		t.Fatalf("primary = %v", got)
	}
	if got := cfg.Chain(spec.Reviewer); len(got) != 1 || got[0] != "zai/glm-5" {
		t.Fatalf("reviewer = %v", got)
	}
	// The legacy "stages" pool decodes without error but selects nothing: the
	// primary chain is the only model pool for main-thread stages now.
	if got := cfg.Chain(spec.Primary); len(got) != 1 || got[0] != "antigravity/gemini-4-neon-high" {
		t.Fatalf("a legacy stages pool must not affect the primary chain: %v", got)
	}
	for key, want := range map[string]string{
		"gemini-4-neon-high":  "antigravity/gemini-4-neon-high",
		"provider/nested/id":  "provider/nested/id",
		"antigravity/some-id": "antigravity/some-id",
	} {
		if got := spec.NormalizeModelKey(key); got != want {
			t.Fatalf("NormalizeModelKey(%q) = %q, want %q", key, got, want)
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

func TestParse(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  spec.Role
		ok    bool
	}{
		{"primary", spec.Primary, true},
		{" scout ", spec.Scout, true},
		{"reviewer", spec.Reviewer, true},
		{"implementer", spec.Implementer, true},
		{"compactor", spec.Compactor, true},
		{"classifier", spec.Classifier, true},
		{"research", "", false},
		{"scouts", "", false},
		{"review", "", false},
		{"implementers", "", false},
		{"compaction", "", false},
		{"", "", false},
		{"bogus", "", false},
		{"Research", "", false},
		{"worker", "", false},
	} {
		got, ok := spec.ParseRole(tt.input)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Parse(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.ok)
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

func TestValid(t *testing.T) {
	for _, r := range spec.AllRoles {
		if !r.Valid() {
			t.Errorf("%s.Valid() = false", r)
		}
	}
	if spec.Role("bogus").Valid() || spec.Role("research").Valid() {
		t.Error("non-canonical roles must not be valid")
	}
}

func TestApplyGlobs(t *testing.T) {
	listed := []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}
	for _, tt := range []struct {
		name               string
		prefs, want, stale []string
	}{
		{"empty", nil, listed, nil},
		{"expand", []string{"ollama-cloud/*", "opencode-go/*"}, []string{listed[1], listed[2], listed[0]}, nil},
		{"deduplicate", []string{listed[2], "ollama-cloud/*", listed[1]}, []string{listed[2], listed[1]}, nil},
		{"stale", []string{"missing/*", listed[0]}, listed[:1], []string{"missing/*"}},
		{"bare", []string{"gemini-*", "gemini-pro"}, nil, []string{"gemini-*", "gemini-pro"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, stale := spec.ApplyModelPrefs(tt.prefs, listed)
			if !slices.Equal(got, tt.want) || !slices.Equal(stale, tt.stale) {
				t.Fatalf("Apply = %v, %v; want %v, %v", got, stale, tt.want, tt.stale)
			}
		})
	}
	for _, tt := range []struct {
		pattern, key string
		want         bool
	}{
		{"ollama-cloud/*", listed[1], true},
		{"ollama-cloud/*", listed[0], false},
		{listed[0], listed[0], true},
		{"gemini-*", "gemini-pro", true},
		{"gemini-?", "gemini-x", false},
	} {
		if got := spec.MatchKey(tt.pattern, tt.key); got != tt.want {
			t.Errorf("MatchKey(%q, %q) = %v", tt.pattern, tt.key, got)
		}
	}
}

func TestLegacyKeysParse(t *testing.T) {
	doc := []byte(`{
		"router":{"enabled":true,"decider":"zai/glm-5.4","primary":{"enabled":true}},
		"decider":"zai/glm-5.4",
		"preferences":["zai/glm-5.4","ollama-cloud/mimo"],
		"roles":{"scout":["zai/glm-5.3-flash"]}
	}`)
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	want := []string{"zai/glm-5.4", "ollama-cloud/mimo"}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, want) {
		t.Fatalf("primary = %v, want %v", got, want)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal err = %v", err)
	}
	if strings.Contains(string(raw), "preferences") || strings.Contains(string(raw), "router") || strings.Contains(string(raw), "decider") {
		t.Fatalf("marshal kept a legacy key: %s", raw)
	}
}

func TestPreferencesMigrateToPrimary(t *testing.T) {
	cfg, err := spec.ParseModelConfig([]byte(`{"preferences":["zai/a","zai/b"]}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	want := []string{"zai/a", "zai/b"}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, want) {
		t.Fatalf("primary = %v, want %v", got, want)
	}
}

func TestExplicitPrimaryWinsOverPreferences(t *testing.T) {
	cfg, err := spec.ParseModelConfig([]byte(`{"preferences":["zai/a"],"roles":{"primary":["zai/b"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"zai/b"}) {
		t.Fatalf("primary = %v, want [zai/b]", got)
	}
}

func TestLegacyStagesAreIgnored(t *testing.T) {
	doc := []byte(`{"roles":{"primary":["zai/a"]},"stages":{"research":["zai/r"],"design":["zai/b","zai/c"],"plan":["zai/d"],"execute":["zai/e"]}}`)
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("a legacy stages pool must still decode: %v", err)
	}
	if got := cfg.Chain(spec.Primary); !slices.Equal(got, []string{"zai/a"}) {
		t.Fatalf("primary = %v, want the primary chain untouched by stages", got)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal err = %v", err)
	}
	if strings.Contains(string(raw), "stages") {
		t.Fatalf("marshal kept the deprecated stages key: %s", raw)
	}

	// An override carrying stages decodes too, and is likewise ignored.
	cfg, err = spec.ParseModelConfig(nil, json.RawMessage(`{"stages":{"design":["zai/z"]}}`))
	if err != nil {
		t.Fatalf("a legacy stages override must still decode: %v", err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 0 {
		t.Fatalf("primary = %v, want empty", got)
	}
}

func TestStagesNoLongerValidateModelKeys(t *testing.T) {
	// The stages validator is gone: malformed entries in the deprecated pool
	// no longer fail a load, while role chains still do.
	for _, doc := range []string{
		`{"stages":{"discover":["zai/a"]}}`,
		`{"stages":{"design":["glm/"]}}`,
		`{"stages":{"design":["zai/*"]}}`,
		`{"stages":{"design":["zai/a","zai/a"]}}`,
	} {
		if _, err := spec.ParseModelConfig([]byte(doc), nil); err != nil {
			t.Errorf("Parse(%s) err = %v, want nil", doc, err)
		}
	}
	_, err := spec.ParseModelConfig([]byte(`{"roles":{"primary":["glm/"]}}`), nil)
	if err == nil || !strings.Contains(err.Error(), "roles.primary") {
		t.Fatalf("err = %v, want a roles.primary error", err)
	}
}

func TestScopeListOrder(t *testing.T) {
	cfg, err := spec.ParseModelConfig([]byte(`{"roles":{"reviewer":["zai/r"],"primary":["zai/p"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/r"}) {
		t.Fatalf("ScopeList = %v, want the reviewer chain", got)
	}
	cfg, err = spec.ParseModelConfig([]byte(`{"roles":{"reviewer":["zai/r"],"primary":["zai/p"],"classifier":["zai/c"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/c"}) {
		t.Fatalf("ScopeList = %v, want the classifier chain", got)
	}
	cfg, err = spec.ParseModelConfig([]byte(`{"roles":{"primary":["zai/p"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/p"}) {
		t.Fatalf("ScopeList = %v, want the primary chain", got)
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

func TestParseDocumentAndOverride(t *testing.T) {
	doc := []byte(`{"roles":{"scout":["zai/file-flash"]}}`)
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 1 || got[0] != "zai/file-flash" {
		t.Fatalf("Parse chain = %v", got)
	}
	cfg, err = spec.ParseModelConfig(doc, json.RawMessage(`{"roles":{"scout":["zai/override-flash"]}}`))
	if err != nil {
		t.Fatalf("Parse with override err = %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 1 || got[0] != "zai/override-flash" {
		t.Fatalf("Parse override chain = %v", got)
	}
	for _, blank := range [][]byte{nil, []byte(""), []byte("  "), []byte("null")} {
		if _, err := spec.ParseModelConfig(blank, nil); err != nil {
			t.Fatalf("Parse(%q) err = %v", blank, err)
		}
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

func TestBuiltinProviders(t *testing.T) {
	cfg := spec.ModelConfig{}
	for _, name := range []string{
		spec.ProviderZAI,
		spec.ProviderOllamaCloud,
		spec.ProviderOpenCodeGo,
		spec.ProviderOpenAI,
		spec.ProviderDeepSeek,
		spec.ProviderOpenRouter,
	} {
		provider, ok := cfg.Provider(name)
		if !ok {
			t.Fatalf("Provider(%q) is missing", name)
		}
		if !strings.HasPrefix(provider.BaseURL, "https://") {
			t.Errorf("Provider(%q).BaseURL = %q", name, provider.BaseURL)
		}
		if !provider.SupportsTools() {
			t.Errorf("Provider(%q) must support tools", name)
		}
		if provider.APIKeyEnv == "" {
			t.Errorf("Provider(%q) has no API key env", name)
		}
	}
	for _, name := range []string{"anthropic", "google", "unknown"} {
		if provider, ok := cfg.Provider(name); ok {
			t.Errorf("Provider(%q) = %+v, want absent", name, provider)
		}
	}
	// Antigravity is a provider like any other, so it answers the same
	// inventory questions its models do.
	provider, ok := cfg.Provider(spec.ProviderAntigravity)
	if !ok {
		t.Fatalf("Provider(%q) is missing", spec.ProviderAntigravity)
	}
	if provider.TransportKind() != spec.ProviderKindAntigravity || provider.Command == "" {
		t.Fatalf("the antigravity provider = %+v", provider)
	}
}

func TestConfiguredProvidersOverrideBuiltins(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		spec.ProviderZAI: {BaseURL: "https://proxy.test/v1", APIKeyEnv: "PROXY_KEY"},
		"selfhosted":     {BaseURL: "http://127.0.0.1:8080/v1", Tools: spec.BoolPtr(true)},
	}}
	provider, ok := cfg.Provider(spec.ProviderZAI)
	if !ok {
		t.Fatal("the configured provider is absent")
	}
	if provider.BaseURL != "https://proxy.test/v1" || provider.APIKeyEnv != "PROXY_KEY" {
		t.Fatalf("provider = %+v, want the configured entry", provider)
	}
	if !provider.SupportsTools() {
		t.Fatal("a configured entry keeps the builtin capabilities it does not set")
	}
	if _, ok := cfg.Provider("selfhosted"); !ok {
		t.Fatal("the custom provider is absent")
	}
}

func TestProviderConfigLoadsFromFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","apiKeyEnv":"PROXY_KEY","tools":true,"jsonSchema":true}}}`)
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := cfg.Provider("proxy")
	if !ok {
		t.Fatal("the file provider is absent")
	}
	if provider.BaseURL != "https://proxy.test/v1" || !provider.SupportsJSONSchema() || !provider.SupportsTools() {
		t.Fatalf("provider = %+v", provider)
	}
	overridden, err := spec.LoadModelConfig(dir, []byte(`{"providers":{"proxy":{"baseURL":"https://other.test/v1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	provider, _ = overridden.Provider("proxy")
	if provider.BaseURL != "https://other.test/v1" || provider.APIKeyEnv != "" {
		t.Fatalf("override provider = %+v, want the override layer whole", provider)
	}
	if _, ok := overridden.Provider(spec.ProviderOpenAI); !ok {
		t.Fatal("the builtin providers must stay available")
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

func TestAPIKeyEnvName(t *testing.T) {
	for provider, want := range map[string]string{
		"zai":          "ZAI_API_KEY",
		"ollama-cloud": "OLLAMA_CLOUD_API_KEY",
		"opencode-go":  "OPENCODE_GO_API_KEY",
		"Mixed.Case":   "MIXED_CASE_API_KEY",
	} {
		if got := spec.APIKeyEnvName(provider); got != want {
			t.Errorf("APIKeyEnvName(%q) = %q, want %q", provider, got, want)
		}
	}
}

func TestBuiltinPresetSelection(t *testing.T) {
	for key, want := range map[string]string{"anthropic/claude-opus": "claude", "fake/echo": "claude", "/": "claude", "deepseek/deepseek-reasoner": "deepseek", "openrouter/deepseek/deepseek-r1": "deepseek", "OpenAI/GPT-5": "openai", "opencode-go/gpt-oss-120b": "openweights", "openai/gpt-5": "openai", "deepseek/deepseek-chat": "deepseek", "google/gemini-2.5-pro": "google", "local/qwen3-coder": "openweights", "moonshot/kimi-k2": "openweights", "zai/glm-4.6": "openweights"} {
		provider, id, _ := strings.Cut(key, "/")
		p := spec.ModelConfig{}.PresetFor(provider, id)
		if p.Name != want || p.LenientArgs != (want != "claude") {
			t.Errorf("%s: %+v", key, p)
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
