package modelconfig_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestLegacyKeysParse(t *testing.T) {
	doc := []byte(`{
		"router":{"enabled":true,"decider":"zai/glm-5.4","primary":{"enabled":true}},
		"decider":"zai/glm-5.4",
		"preferences":["zai/glm-5.4","ollama-cloud/mimo"],
		"roles":{"scout":["zai/glm-5.3-flash"]}
	}`)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	want := []string{"zai/glm-5.4", "ollama-cloud/mimo"}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, want) {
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
	cfg, err := modelconfig.Parse([]byte(`{"preferences":["zai/a","zai/b"]}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	want := []string{"zai/a", "zai/b"}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, want) {
		t.Fatalf("primary = %v, want %v", got, want)
	}
}

func TestExplicitPrimaryWinsOverPreferences(t *testing.T) {
	cfg, err := modelconfig.Parse([]byte(`{"preferences":["zai/a"],"roles":{"primary":["zai/b"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"zai/b"}) {
		t.Fatalf("primary = %v, want [zai/b]", got)
	}
}

func TestLegacyStagesAreIgnored(t *testing.T) {
	doc := []byte(`{"roles":{"primary":["zai/a"]},"stages":{"research":["zai/r"],"design":["zai/b","zai/c"],"plan":["zai/d"],"execute":["zai/e"]}}`)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatalf("a legacy stages pool must still decode: %v", err)
	}
	if got := cfg.Chain(role.Primary); !slices.Equal(got, []string{"zai/a"}) {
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
	cfg, err = modelconfig.Parse(nil, json.RawMessage(`{"stages":{"design":["zai/z"]}}`))
	if err != nil {
		t.Fatalf("a legacy stages override must still decode: %v", err)
	}
	if got := cfg.Chain(role.Primary); len(got) != 0 {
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
		if _, err := modelconfig.Parse([]byte(doc), nil); err != nil {
			t.Errorf("Parse(%s) err = %v, want nil", doc, err)
		}
	}
	_, err := modelconfig.Parse([]byte(`{"roles":{"primary":["glm/"]}}`), nil)
	if err == nil || !strings.Contains(err.Error(), "roles.primary") {
		t.Fatalf("err = %v, want a roles.primary error", err)
	}
}

func TestScopeListOrder(t *testing.T) {
	cfg, err := modelconfig.Parse([]byte(`{"roles":{"reviewer":["zai/r"],"primary":["zai/p"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/r"}) {
		t.Fatalf("ScopeList = %v, want the reviewer chain", got)
	}
	cfg, err = modelconfig.Parse([]byte(`{"roles":{"reviewer":["zai/r"],"primary":["zai/p"],"classifier":["zai/c"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/c"}) {
		t.Fatalf("ScopeList = %v, want the classifier chain", got)
	}
	cfg, err = modelconfig.Parse([]byte(`{"roles":{"primary":["zai/p"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeList(); !slices.Equal(got, []string{"zai/p"}) {
		t.Fatalf("ScopeList = %v, want the primary chain", got)
	}
}

func TestScopeConfigDefaults(t *testing.T) {
	if got := (modelconfig.Config{}).ScopeConfig(); got != (modelconfig.Scope{Mode: modelconfig.ScopeWarn, EveryTurns: 3}) {
		t.Fatalf("ScopeConfig = %+v", got)
	}
	cfg, err := modelconfig.Parse([]byte(`{"scope":{"mode":"enforce","everyTurns":5}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.ScopeConfig(); got != (modelconfig.Scope{Mode: modelconfig.ScopeEnforce, EveryTurns: 5}) {
		t.Fatalf("ScopeConfig = %+v", got)
	}
}
