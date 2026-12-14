package modelconfig_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestLoadWithoutFileHasNoPreferences(t *testing.T) {
	for _, dir := range []string{t.TempDir(), ""} {
		cfg, err := modelconfig.Load(dir, nil)
		if err != nil {
			t.Fatalf("Load(%q) err = %v", dir, err)
		}
		if !reflect.DeepEqual(cfg, modelconfig.Config{}) {
			t.Fatalf("Load(%q) = %+v, want no preferences: every role then uses the harness inventory order", dir, cfg)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() = %v", err)
		}
	}
}

func TestConfigJSONHoldsOnlyRolesAndScope(t *testing.T) {
	cfg := modelconfig.Config{
		Roles: map[role.Role][]string{
			role.Primary:  {"zai/glm-5.4"},
			role.Scout:    {"zai/glm-5.3-flash"},
			role.Reviewer: {"antigravity/gemini-x", "zai/glm-5.4"},
		},
		Scope: &modelconfig.Scope{Mode: modelconfig.ScopeWarn, EveryTurns: 3},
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
	if raw, err := json.Marshal(modelconfig.Config{}); err != nil || string(raw) != `{}` {
		t.Fatalf("empty json = %s (%v)", raw, err)
	}
}

func TestLoadFileReplacesOnlyItsKey(t *testing.T) {
	cases := []struct {
		name string
		file string
		want modelconfig.Config
	}{
		{"canonical roles", `{"roles":{"scout":["zai/custom-flash"],"reviewer":["antigravity/gemini-x","zai/glm-5.4"]}}`, modelconfig.Config{Roles: map[role.Role][]string{
			role.Scout:    {"zai/custom-flash"},
			role.Reviewer: {"antigravity/gemini-x", "zai/glm-5.4"},
		}}},
		{"preferences migrate to primary", `{"preferences":[]}`, modelconfig.Config{}},
		{"excludeProviders", `{"excludeProviders":["cloudflare-workers-ai"]}`, modelconfig.Config{ExcludeProviders: []string{"cloudflare-workers-ai"}}},
		{"empty lists mean inventory order", `{"roles":{"primary":[],"scout":[],"reviewer":[],"implementer":[],"compactor":[]}}`, modelconfig.Config{Roles: map[role.Role][]string{
			role.Primary:     {},
			role.Scout:       {},
			role.Reviewer:    {},
			role.Implementer: {},
			role.Compactor:   {},
		}}},
		{"a second role leaves the others alone", `{"roles":{"scout":["zai/custom-flash"],"reviewer":["zai/glm-5.4"]}}`, modelconfig.Config{Roles: map[role.Role][]string{
			role.Scout:    {"zai/custom-flash"},
			role.Reviewer: {"zai/glm-5.4"},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file)
			cfg, err := modelconfig.Load(dir, nil)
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
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil || cfg.MaxTokensFor("provider/a") != 4000 {
		t.Fatalf("file limits = %v, %v", cfg.MaxTokens, err)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"maxTokens":{"provider/b":8000}}`))
	// Layers merge per key: the override adds provider/b and keeps provider/a.
	if err != nil || cfg.MaxTokensFor("provider/a") != 4000 || cfg.MaxTokensFor("provider/b") != 8000 {
		t.Fatalf("override limits = %v, %v", cfg.MaxTokens, err)
	}
	for _, raw := range []string{`{"maxTokens":{"/a":1}}`, `{"maxTokens":{"p/":1}}`, `{"maxTokens":{"p/a":0}}`, `{"maxTokens":{"p/a":-1}}`, `{"maxTokens":{},"other":1}`} {
		if _, err := modelconfig.Load(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestLoadEmptyObjectAndNullsKeepEveryRoleUnset(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"roles":{"scout":["zai/custom-flash"]}}`)
	cfg, err := modelconfig.Load(dir, json.RawMessage(`{"roles":null}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if want := (modelconfig.Config{Roles: map[role.Role][]string{role.Scout: {"zai/custom-flash"}}}); !reflect.DeepEqual(cfg, want) {
		t.Fatalf("a null override must keep the file value: %+v, want %+v", cfg, want)
	}
	cfg, err = modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if !reflect.DeepEqual(cfg, modelconfig.Config{Roles: map[role.Role][]string{role.Scout: {"zai/custom-flash"}}}) {
		t.Fatalf("an absent key must stay unset: %+v", cfg)
	}
}

func TestLoadOverrideBeatsFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"roles":{"scout":["zai/file-flash"],"reviewer":["zai/glm-5.4"]},"excludeProviders":["cloudflare-workers-ai"]}`)
	override := json.RawMessage(`{"roles":{"scout":["opencode-go/custom-go"]},"excludeProviders":["zai"]}`)
	cfg, err := modelconfig.Load(dir, override)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	want := modelconfig.Config{Roles: map[role.Role][]string{
		role.Scout:    {"opencode-go/custom-go"},
		role.Reviewer: {"zai/glm-5.4"},
	}, ExcludeProviders: []string{"cloudflare-workers-ai", "zai"}}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load = %+v\nwant %+v", cfg, want)
	}

	withoutDir, err := modelconfig.Load("", override)
	if err != nil {
		t.Fatalf("Load without agentDir err = %v", err)
	}
	if want := (modelconfig.Config{Roles: map[role.Role][]string{role.Scout: {"opencode-go/custom-go"}}, ExcludeProviders: []string{"zai"}}); !reflect.DeepEqual(withoutDir, want) {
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
			_, err := modelconfig.Load(dir, nil)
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
		_, err := modelconfig.Load(dir, nil)
		if err == nil || !strings.Contains(err.Error(), `antigravity models are not allowed`) {
			t.Fatalf("Load(%s) err = %v", body, err)
		}
	}
}

func TestLoadSkipsBlankOverride(t *testing.T) {
	for _, raw := range []string{"", "null", "   ", "\nnull\r\n"} {
		cfg, err := modelconfig.Load(t.TempDir(), json.RawMessage(raw))
		if err != nil {
			t.Fatalf("Load(override %q) err = %v", raw, err)
		}
		if !reflect.DeepEqual(cfg, modelconfig.Config{}) {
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
			_, err := modelconfig.Load(dir, json.RawMessage(tc.override))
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
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got, want := cfg.Chain(role.Scout), []string{"openai/x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Chain(scout) = %q, want %q", got, want)
	}
}

func TestExcludeProvidersAllowsExcludedRolesAndDecider(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"excludeProviders":["cloudflare-workers-ai","antigravity"],"roles":{"implementer":["cloudflare-workers-ai/@cf/cloudflare/clef-flash","antigravity/gemini-x"]},"router":{"enabled":true,"decider":"cloudflare-workers-ai/@cf/cloudflare/clef-flash","deciderMode":"classify"}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	for _, provider := range []string{"cloudflare-workers-ai", "antigravity"} {
		if !cfg.Excluded(provider) {
			t.Fatalf("Excluded(%q) = false", provider)
		}
	}
	if cfg.Excluded("cloudflare") || !cfg.ExcludedKey("cloudflare-workers-ai/@cf/cloudflare/clef-flash") || !cfg.ExcludedKey(modelconfig.AntigravityKey("gemini-x")) || cfg.ExcludedKey("zai/glm-5.4") {
		t.Fatalf("ExcludedKey returned unexpected results")
	}
}

func TestLoadToleratesLegacyRouterKeys(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"router":{"enabled":true,"decider":"zai/glm-5.4"},"decider":"zai/glm-5.4","preferences":["zai/glm-5.4"]}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("legacy keys must be tolerated: %v", err)
	}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"zai/glm-5.4"}) {
		t.Fatalf("primary = %v", got)
	}
}

func TestLoadEmptyFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "")
	_, err := modelconfig.Load(dir, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "workflow-models.json: ") {
		t.Fatalf("Load with an empty file err = %v, want a workflow-models.json: error", err)
	}
}

func TestLoadFileReadError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(modelconfig.Path(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := modelconfig.Load(dir, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "workflow-models.json:") {
		t.Fatalf("Load with an unreadable file err = %v, want a workflow-models.json: error", err)
	}
}

func TestPath(t *testing.T) {
	if got := modelconfig.Path(filepath.Join("agent", "dir")); got != filepath.Join("agent", "dir", "workflow-models.json") {
		t.Fatalf("Path = %q", got)
	}
	if modelconfig.FileName != "workflow-models.json" {
		t.Fatalf("FileName = %q", modelconfig.FileName)
	}
}

func TestAntigravityKeys(t *testing.T) {
	if got := modelconfig.AntigravityKey("gemini-x"); got != "antigravity/gemini-x" {
		t.Fatalf("AntigravityKey = %q", got)
	}
	if got := modelconfig.AntigravityID("antigravity/gemini-x"); got != "gemini-x" {
		t.Fatalf("AntigravityID = %q", got)
	}
	if got := modelconfig.AntigravityID("zai/glm-5.4"); got != "zai/glm-5.4" {
		t.Fatalf("AntigravityID of a worker key must leave it alone: %q", got)
	}
	for _, key := range []string{"antigravity/gemini-x", "antigravity/anything"} {
		if !modelconfig.IsAntigravity(key) {
			t.Fatalf("IsAntigravity(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"zai/glm-5.4", "antigravity-fork/x", "antigravity", "", "/x"} {
		if modelconfig.IsAntigravity(key) {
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
		if got := modelconfig.JoinOr(items); got != want {
			t.Errorf("JoinOr(%q) = %q, want %q", items, got, want)
		}
	}
}

func TestApplyNarrowsWithoutSubstituting(t *testing.T) {
	equal := reflect.DeepEqual
	keys, stale := modelconfig.Apply([]string{"zai/gone", "zai/a", "opencode-go/gone"}, []string{"opencode-go/x", "zai/a", "zai/b"})
	if !equal(keys, []string{"zai/a"}) || !equal(stale, []string{"zai/gone", "opencode-go/gone"}) {
		t.Fatalf("Apply = (%q, %q), want only the listed preference and both stale ones reported", keys, stale)
	}
	keys, stale = modelconfig.Apply(nil, []string{"a", "b"})
	if !equal(keys, []string{"a", "b"}) || stale != nil {
		t.Fatalf("Apply without preferences = (%q, %q), want the inventory order", keys, stale)
	}
	keys, stale = modelconfig.Apply([]string{"zai/gone"}, nil)
	if keys != nil || !equal(stale, []string{"zai/gone"}) {
		t.Fatalf("Apply against an empty inventory = (%q, %q), want nothing substituted", keys, stale)
	}
}

func writeFile(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(modelconfig.Path(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShellGuardConfigDefaultsAndValidation(t *testing.T) {
	for _, cfg := range []modelconfig.Config{{}, {ShellGuard: &modelconfig.ShellGuard{}}} {
		if got := cfg.ShellGuardConfig(); got.Mode != modelconfig.GateWarn {
			t.Fatalf("ShellGuardConfig() = %+v, want warn", got)
		}
	}
	dir := t.TempDir()
	for _, mode := range []string{modelconfig.GateStrict, modelconfig.GateWarn, modelconfig.GateOff} {
		cfg, err := modelconfig.Load(dir, json.RawMessage(`{"shellGuard":{"mode":"`+mode+`"}}`))
		if err != nil {
			t.Fatalf("Load(%q) err = %v", mode, err)
		}
		if got := cfg.ShellGuardConfig().Mode; got != mode {
			t.Fatalf("ShellGuardConfig().Mode = %q, want %q", got, mode)
		}
	}
	writeFile(t, dir, `{"shellGuard":{"mode":"strict"}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ShellGuardConfig().Mode; got != modelconfig.GateStrict {
		t.Fatalf("file mode = %q, want strict", got)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"shellGuard":{"mode":"off"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ShellGuardConfig().Mode; got != modelconfig.GateOff {
		t.Fatalf("merged mode = %q, want off", got)
	}
	for _, raw := range []string{
		`{"shellGuard":{"mode":"sometimes"}}`,
		`{"shellGuard":{"unknown":true}}`,
	} {
		if _, err := modelconfig.Load(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestFastBreakerConfigDefaultsOverridesAndClamping(t *testing.T) {
	got := (modelconfig.Config{}).FastBreakerConfig()
	want := modelconfig.FastBreaker{Mode: modelconfig.FastEnforce, RedStage: modelconfig.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}
	if got != want {
		t.Fatalf("FastBreakerConfig defaults = %+v, want %+v", got, want)
	}
	cases := []struct {
		body string
		want modelconfig.FastBreaker
	}{
		{`{"fastBreaker":{"mode":"warn","yellowTokens":1000,"redTokens":2000,"yellowTurns":5,"redTurns":8,"spendBudget":9000}}`, modelconfig.FastBreaker{Mode: modelconfig.GateWarn, RedStage: modelconfig.FastStageDesign, YellowTokens: 1000, RedTokens: 2000, YellowTurns: 5, RedTurns: 8, SpendBudget: 9000}},
		{`{"fastBreaker":{"mode":"off"}}`, modelconfig.FastBreaker{Mode: modelconfig.GateOff, RedStage: modelconfig.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}},
		{`{"fastBreaker":{"yellowTokens":5000,"redTokens":1000,"yellowTurns":10,"redTurns":4}}`, modelconfig.FastBreaker{Mode: modelconfig.FastEnforce, RedStage: modelconfig.FastStageDesign, YellowTokens: 5000, RedTokens: 5000, YellowTurns: 10, RedTurns: 10, SpendBudget: 50000}},
		{`{"fastBreaker":{"yellowTurns":5}}`, modelconfig.FastBreaker{Mode: modelconfig.FastEnforce, RedStage: modelconfig.FastStageDesign, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 5, RedTurns: 10, SpendBudget: 320000}},
		{`{"fastBreaker":{"redStage":"plan"}}`, modelconfig.FastBreaker{Mode: modelconfig.FastEnforce, RedStage: modelconfig.FastStagePlan, YellowTokens: 32000, RedTokens: 64000, YellowTurns: 12, RedTurns: 24, SpendBudget: 768000}},
		{`{"fastBreaker":{"yellowTokens":0,"redTokens":-1,"yellowTurns":0,"redTurns":-2,"spendBudget":-3}}`, want},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeFile(t, dir, tc.body)
		cfg, err := modelconfig.Load(dir, nil)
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
		if _, err := modelconfig.Load(t.TempDir(), json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestFastBreakerAutoTuneParseAndOverrides(t *testing.T) {
	if got := (modelconfig.Config{}).FastBreakerConfig().AutoTune; got {
		t.Fatalf("FastBreakerConfig().AutoTune = %v, want false", got)
	}
	cfg, err := modelconfig.Load(t.TempDir(), json.RawMessage(`{"fastBreaker":{"autoTune":true,"yellowTokens":1000}}`))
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
	if got := (modelconfig.Config{}).FastBreakerOverrides(); got != (modelconfig.FastBreaker{}) {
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
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != modelconfig.GateWarn || got.YellowTokens != 1000 {
		t.Fatalf("file FastBreakerConfig = %+v, want warn/1000", got)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"fastBreaker":{"yellowTokens":2000}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != modelconfig.FastEnforce || got.YellowTokens != 2000 {
		t.Fatalf("override FastBreakerConfig = %+v, want enforce/2000", got)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"fastBreaker":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.FastBreakerConfig(); got.Mode != modelconfig.GateWarn || got.YellowTokens != 1000 {
		t.Fatalf("a null override must keep the file value: %+v", got)
	}
}

func TestSkillsConfigDefaultsAndClamping(t *testing.T) {
	got := (modelconfig.Config{}).SkillsConfig()
	if got.Mode != modelconfig.SkillsAuto || got.Max != 5 {
		t.Fatalf("SkillsConfig defaults = %+v, want auto with 5", got)
	}
	cases := []struct {
		body string
		mode string
		max  int
	}{
		{`{"skills":{"mode":"lexical","max":8}}`, modelconfig.SkillsLexical, 8},
		{`{"skills":{"mode":"off"}}`, modelconfig.SkillsOff, 5},
		{`{"skills":{"max":10}}`, modelconfig.SkillsAuto, 10},
		{`{"skills":{"max":99}}`, modelconfig.SkillsAuto, 10},
		{`{"skills":{"max":-4}}`, modelconfig.SkillsAuto, 1},
		{`{"skills":{"max":0}}`, modelconfig.SkillsAuto, 5},
		{`{}`, modelconfig.SkillsAuto, 5},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeFile(t, dir, tc.body)
		cfg, err := modelconfig.Load(dir, nil)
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
	cfg, err := modelconfig.Load(dir, json.RawMessage(`{"skills":{"max":3}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != modelconfig.SkillsAuto || got.Max != 3 {
		t.Fatalf("SkillsConfig after override = %+v, want auto/3", got)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"skills":{"mode":"off","max":2}}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != modelconfig.SkillsOff || got.Max != 2 {
		t.Fatalf("SkillsConfig after full override = %+v, want off/2", got)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"skills":null}`))
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	if got := cfg.SkillsConfig(); got.Mode != modelconfig.SkillsLexical || got.Max != 8 {
		t.Fatalf("a null override must keep the file value: %+v", got)
	}
}

func TestSkillsConfigRejectsUnknownMode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"skills":{"mode":"bogus"}}`)
	_, err := modelconfig.Load(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "skills:") {
		t.Fatalf("Load err = %v, want a skills error", err)
	}
	writeFile(t, dir, `{"skills":{"mode":"auto"}}`)
	if _, err := modelconfig.Load(dir, nil); err != nil {
		t.Fatalf("Load(auto) err = %v", err)
	}
	if _, err := modelconfig.Load(t.TempDir(), json.RawMessage(`{"skills":{"mode":"nope"}}`)); err == nil {
		t.Fatalf("an unknown override mode must fail")
	}
}

func TestLoadDriverAndPrimary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"driver":"acp","roles":{"primary":["zai/glm-5.4","cloudflare-workers-ai/@cf/cloudflare/clef-flash"]}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	// The deprecated driver key stays decodable but selects nothing: models
	// name their provider, and a bare id means an Antigravity model.
	want := modelconfig.Config{Roles: map[role.Role][]string{role.Primary: {"zai/glm-5.4", "cloudflare-workers-ai/@cf/cloudflare/clef-flash"}}}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load = %+v\nwant %+v", cfg, want)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"driver":"api","roles":{"primary":[]}}`))
	if err != nil {
		t.Fatalf("Load override err = %v", err)
	}
	if want := (modelconfig.Config{Roles: map[role.Role][]string{role.Primary: {}}}); !reflect.DeepEqual(cfg, want) {
		t.Fatalf("override = %+v\nwant %+v", cfg, want)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"driver":null,"roles":null}`))
	if err != nil {
		t.Fatalf("Load null override err = %v", err)
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("a null override must keep the file value: %+v, want %+v", cfg, want)
	}
	if raw, err := json.Marshal(modelconfig.Config{Roles: map[role.Role][]string{role.Primary: {"zai/a"}}}); err != nil || !strings.Contains(string(raw), `"primary":["zai/a"]`) {
		t.Fatalf("json = %s (%v)", raw, err)
	}
	if raw, err := json.Marshal(modelconfig.Config{}); err != nil || string(raw) != `{}` {
		t.Fatalf("a config with no driver marshals as {}: %s (%v)", raw, err)
	}
}

func TestBareModelKeysBecomeAntigravity(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"driver":"api","roles":{"primary":["gemini-4-neon-high"],"reviewer":["zai/glm-5"]},"stages":{"research":["gemini-4-carbon"]}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("a legacy bare id must load: %v", err)
	}
	if got := cfg.Chain(role.Primary); len(got) != 1 || got[0] != "antigravity/gemini-4-neon-high" {
		t.Fatalf("primary = %v", got)
	}
	if got := cfg.Chain(role.Reviewer); len(got) != 1 || got[0] != "zai/glm-5" {
		t.Fatalf("reviewer = %v", got)
	}
	// The legacy "stages" pool decodes without error but selects nothing: the
	// primary chain is the only model pool for main-thread stages now.
	if got := cfg.Chain(role.Primary); len(got) != 1 || got[0] != "antigravity/gemini-4-neon-high" {
		t.Fatalf("a legacy stages pool must not affect the primary chain: %v", got)
	}
	for key, want := range map[string]string{
		"gemini-4-neon-high":  "antigravity/gemini-4-neon-high",
		"provider/nested/id":  "provider/nested/id",
		"antigravity/some-id": "antigravity/some-id",
	} {
		if got := modelconfig.NormalizeModelKey(key); got != want {
			t.Fatalf("NormalizeModelKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestContextWindows(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"contextWindows":{"provider/a":200000}}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil || cfg.ContextWindowFor("provider/a") != 200000 {
		t.Fatalf("file windows = %v, %v", cfg.ContextWindows, err)
	}
	cfg, err = modelconfig.Load(dir, json.RawMessage(`{"contextWindows":{"provider/b":128000}}`))
	if err != nil || cfg.ContextWindowFor("provider/a") != 200000 || cfg.ContextWindowFor("provider/b") != 128000 {
		t.Fatalf("override windows = %v, %v", cfg.ContextWindows, err)
	}
	for _, raw := range []string{`{"contextWindows":{"/a":1}}`, `{"contextWindows":{"p/":1}}`, `{"contextWindows":{"p/a":0}}`, `{"contextWindows":{"p/a":-1}}`, `{"contextWindows":{},"other":1}`} {
		if _, err := modelconfig.Load(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestEvidenceConfigDefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.EvidenceConfig()
	if got.Enabled == nil || !*got.Enabled || got.Gate != modelconfig.GateWarn || got.PreExecuteChecks == nil || !*got.PreExecuteChecks {
		t.Fatalf("evidence defaults = %+v", got)
	}
	writeFile(t, dir, `{"evidence":{"enabled":false,"gate":"strict","coverage":true,"precise":true,"maxCheckMs":1000,"preExecuteChecks":false}}`)
	cfg, err = modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got = cfg.EvidenceConfig()
	if got.Enabled == nil || *got.Enabled || got.Gate != modelconfig.GateStrict || !got.Coverage || !got.Precise || got.MaxCheckMS != 1000 || got.PreExecuteChecks == nil || *got.PreExecuteChecks {
		t.Fatalf("evidence override = %+v", got)
	}
	for _, raw := range []string{
		`{"evidence":{"gate":"sometimes"}}`,
		`{"evidence":{"maxCheckMs":-1}}`,
		`{"evidence":{"unknown":true}}`,
	} {
		if _, err := modelconfig.Load(dir, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
