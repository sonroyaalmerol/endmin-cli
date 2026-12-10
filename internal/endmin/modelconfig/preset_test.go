package modelconfig_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestBuiltinPresetSelection(t *testing.T) {
	for key, want := range map[string]string{"anthropic/claude-opus": "claude", "fake/echo": "claude", "/": "claude", "deepseek/deepseek-reasoner": "deepseek", "openrouter/deepseek/deepseek-r1": "deepseek", "OpenAI/GPT-5": "openai", "opencode-go/gpt-oss-120b": "openweights", "openai/gpt-5": "openai", "deepseek/deepseek-chat": "deepseek", "google/gemini-2.5-pro": "google", "local/qwen3-coder": "openweights", "moonshot/kimi-k2": "openweights", "zai/glm-4.6": "openweights"} {
		provider, id, _ := strings.Cut(key, "/")
		p := modelconfig.Config{}.PresetFor(provider, id)
		if p.Name != want || p.LenientArgs != (want != "claude") {
			t.Errorf("%s: %+v", key, p)
		}
	}
}

func TestPresetLayers(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"presets":[{"name":"deepseek","nudge":"retry {stage}","maxNudges":0}]}`)
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.PresetFor("relay", "deepseek-v3")
	if p.LenientArgs || p.Nudges() != 0 || p.NudgeText("Plan") != "retry Plan" {
		t.Fatal(p)
	}
	cfg, err = modelconfig.Load(dir, []byte(`{"presets":[{"name":"first","match":["*"]},{"name":"claude","match":["*"]}]}`))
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
		_, err := modelconfig.Load("", []byte(`{"presets":[`+body+`]}`))
		if err == nil || !strings.Contains(err.Error(), "presets:") {
			t.Errorf("expected preset error, got %v", err)
		}
	}
}
