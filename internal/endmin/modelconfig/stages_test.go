package modelconfig_test

import (
	"encoding/json"
	"reflect"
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
	if cfg.Router == nil || cfg.Router.Decider != "zai/glm-5.4" {
		t.Fatalf("Router = %+v", cfg.Router)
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
	if got := cfg.StageList(modelconfig.StageResearch); !slices.Equal(got, want) {
		t.Fatalf("StageList = %v, want %v", got, want)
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

func TestStageListFallsBackToPrimary(t *testing.T) {
	cfg, err := modelconfig.Parse([]byte(`{"roles":{"primary":["zai/a"]},"stages":{"design":["zai/b","zai/c"]}}`), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.StageList(modelconfig.StageDesign); !slices.Equal(got, []string{"zai/b", "zai/c"}) {
		t.Fatalf("design = %v", got)
	}
	for _, stage := range []string{modelconfig.StageResearch, modelconfig.StagePlan, modelconfig.StageExecute} {
		if got := cfg.StageList(stage); !slices.Equal(got, []string{"zai/a"}) {
			t.Fatalf("%s = %v, want the primary chain", stage, got)
		}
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

func TestStagesValidate(t *testing.T) {
	bad := []struct {
		name string
		doc  string
		want string
	}{
		{"unknown stage", `{"stages":{"discover":["zai/a"]}}`, `stages: "discover": unknown stage`},
		{"bad key", `{"stages":{"design":["glm"]}}`, `stages.design: "glm": must be provider/id`},
		{"pattern", `{"stages":{"design":["zai/*"]}}`, `stages.design: "zai/*": patterns are not allowed`},
		{"duplicate", `{"stages":{"design":["zai/a","zai/a"]}}`, `stages.design: "zai/a": duplicate entry`},
		{"bad scope mode", `{"scope":{"mode":"loud"}}`, `scope: "loud"`},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			_, err := modelconfig.Parse([]byte(tt.doc), nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	good := `{"stages":{"research":["zai/a"],"design":["antigravity/gemini-x","zai/b"],"plan":["zai/c"],"execute":["zai/d"]},"scope":{"mode":"off","everyTurns":2}}`
	cfg, err := modelconfig.Parse([]byte(good), nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if !reflect.DeepEqual(cfg.Stages[modelconfig.StageDesign], []string{"antigravity/gemini-x", "zai/b"}) {
		t.Fatalf("design = %v", cfg.Stages[modelconfig.StageDesign])
	}
}

func TestStagesMergePerKey(t *testing.T) {
	cfg, err := modelconfig.Parse(
		[]byte(`{"stages":{"design":["zai/a"],"plan":["zai/b"]}}`),
		json.RawMessage(`{"stages":{"design":["zai/c"]}}`),
	)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Stages[modelconfig.StageDesign]; !slices.Equal(got, []string{"zai/c"}) {
		t.Fatalf("design = %v", got)
	}
	if got := cfg.Stages[modelconfig.StagePlan]; !slices.Equal(got, []string{"zai/b"}) {
		t.Fatalf("plan = %v", got)
	}
}

func TestMarshalOmitsRouterEvenWhenKnown(t *testing.T) {
	cfg := modelconfig.Config{Router: &modelconfig.Router{Enabled: false, Decider: "zai/x"}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal err = %v", err)
	}
	if string(raw) != `{}` {
		t.Fatalf("json = %s, want {}", raw)
	}
}
