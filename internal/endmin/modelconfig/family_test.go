package modelconfig_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

func TestModelTraitsAndEligibility(t *testing.T) {
	cfg := modelconfig.DefaultRouter()
	for _, tc := range []struct {
		key, family string
		open        bool
		tier        modelconfig.Tier
		eligible    bool
	}{
		{"opencode-go/grok-4.7", "grok", false, modelconfig.TierFrontier, false},
		{"opencode-go/gemini-4-argon", "gemini", false, modelconfig.TierFrontier, false},
		{"ollama-cloud/claude-haiku-5-5", "claude", false, modelconfig.TierLight, false},
		{"opencode-go/gpt-5", "gpt", false, modelconfig.TierFrontier, false},
		{"opencode-go/gpt-oss-120b", "gpt-oss", true, modelconfig.TierStandard, true},
		{"ollama-cloud/kimi-k3.1-pro", "kimi", true, modelconfig.TierStandard, true},
		{"opencode-go/qwen4-max", "qwen", false, modelconfig.TierFrontier, false},
		{"opencode-go/qwen3.8-max", "qwen", false, modelconfig.TierFrontier, false},
		{"opencode-go/qwen-plus", "qwen", false, modelconfig.TierFrontier, false},
		{"opencode-go/qwen-turbo", "qwen", false, modelconfig.TierFrontier, false},
		{"opencode-go/qwen3-coder", "qwen", true, modelconfig.TierStandard, true},
		{"opencode-go/qwen3-coder-plus", "qwen", true, modelconfig.TierStandard, true},
		{"ollama-cloud/muse-spark-open", "muse", true, modelconfig.TierStandard, true},
		{"ollama-cloud/muse-spark", "muse", false, modelconfig.TierFrontier, false},
		{"ollama-cloud/longcat-flash", "longcat", true, modelconfig.TierLight, true},
		{"ollama-cloud/step-3.5", "step", true, modelconfig.TierStandard, true},
		{"ollama-cloud/hy4", "", false, modelconfig.TierStandard, true},
		{"ollama-cloud/nemotron-3-super", "nemotron", true, modelconfig.TierStandard, true},
		{"ollama-cloud/gemma4:31b", "gemma", true, modelconfig.TierStandard, true},
		{"ollama-cloud/mistral-large-4", "mistral", true, modelconfig.TierStandard, true},
		{"opencode-go/minimax-m4", "minimax", true, modelconfig.TierStandard, true},
		{"opencode-go/glm-5.4", "glm", true, modelconfig.TierStandard, true},
		{"ollama-cloud/deepseek-v4-pro:0813", "deepseek", true, modelconfig.TierStandard, true},
		{"opencode-go/big-pickle", "", false, modelconfig.TierStandard, true},
		{"openai-codex/gpt-6.2-astra", "gpt", false, modelconfig.TierFrontier, true},
		{"openai-codex/gpt-6.2-sol", "gpt", false, modelconfig.TierFrontier, true},
		{"zai/glm-5.4", "glm", true, modelconfig.TierStandard, true},
		{"google/gemini-3-pro", "gemini", false, modelconfig.TierFrontier, true},
		{"openai/gpt-5-mini", "gpt", false, modelconfig.TierLight, true},
		{"google/gemini-2.5-flash", "gemini", false, modelconfig.TierLight, true},
		{"anthropic/claude-haiku-4-5", "claude", false, modelconfig.TierLight, true},
		{"ollama/qwen3-8b", "qwen", true, modelconfig.TierLight, true},
		{"opencode-go/gpt-oss-20b", "gpt-oss", true, modelconfig.TierLight, true},
		{"opencode-go/qwen3-coder-480b-a35b", "qwen", true, modelconfig.TierStandard, true},
		{"opencode-go/Qwen/Mistral-Large:gpt-oss", "mistral", false, modelconfig.TierFrontier, false},
		{"opencode-go/mistral-nemo-32b", "mistral", true, modelconfig.TierLight, true},
		{"local/qwen-7b-32.5b", "qwen", true, modelconfig.TierStandard, true},
	} {
		t.Run(tc.key, func(t *testing.T) {
			want := modelconfig.Traits{Family: tc.family, Known: tc.family != "", Open: tc.open, Tier: tc.tier}
			if got := cfg.Traits(tc.key); got != want {
				t.Errorf("Traits = %+v, want %+v", got, want)
			}
			reason := ""
			if !tc.eligible {
				reason = modelconfig.IneligibleProprietary
			}
			if ok, why := cfg.Eligible(tc.key); ok != tc.eligible || why != reason {
				t.Errorf("Eligible = %t, %q; want %t, %q", ok, why, tc.eligible, reason)
			}
		})
	}
}

func TestUnknownFamilyPolicy(t *testing.T) {
	for _, tc := range []struct {
		key   string
		rules map[string]string
		allow bool
	}{
		{"opencode-go/ergo", nil, true},
		{"opencode-go/ergo", map[string]string{"opencode-go/*": "deny"}, false},
		{"opencode-go/ergo", map[string]string{"opencode-go/*": "deny", "opencode-go/ergo*": "allow"}, true},
		{"ollama-cloud/hy4", map[string]string{"opencode-go/*": "deny"}, true},
	} {
		cfg := modelconfig.Router{UnknownFamilies: tc.rules, Unscored: modelconfig.UnscoredDrop}.Layered()
		ok, reason := cfg.Eligible(tc.key)
		if !cfg.DropUnscored() || ok != tc.allow || (!ok && reason != modelconfig.IneligibleUnknown) || (ok && reason != "") {
			t.Errorf("layered policy %v: %s eligible=%v reason=%q drop=%v", tc.rules, tc.key, ok, reason, cfg.DropUnscored())
		}
	}
}

func TestInvalidFallbackPolicies(t *testing.T) {
	for _, cfg := range []modelconfig.Router{{Unscored: "maybe"}, {UnknownFamilies: map[string]string{"*": "block"}}, {UnknownFamilies: map[string]string{"": "allow"}}} {
		if cfg.Validate() == nil {
			t.Errorf("accepted invalid policy: %+v", cfg)
		}
	}
}

func TestModelOverrides(t *testing.T) {
	cfg := modelconfig.Router{
		ModelClasses: map[string]string{"opencode-go/big-*": "proprietary", "opencode-go/grok*": "open"},
		Tiers:        map[string]string{"openai-codex/*": "standard", "openai-codex/gpt-6.2-*": "frontier", "local/x*": "standard", "local/*x": "light"},
	}.Layered()
	for key, want := range map[string]modelconfig.Tier{"OPENAI-CODEX/gpt-6.2-astra": modelconfig.TierFrontier, "openai-codex/gpt-6-astra": modelconfig.TierStandard, "local/xx": modelconfig.TierLight} {
		if got := cfg.Traits(key).Tier; got != want {
			t.Errorf("Traits(%s).Tier = %s, want %s", key, got, want)
		}
	}
	keys := []string{"opencode-go/big-pickle", "opencode-go/grok-4.7", "opencode-go/gemini-4-argon", "opencode-go/minimax-m4"}
	kept, excluded := cfg.FilterEligible(keys)
	if !slices.Equal(kept, []string{keys[1], keys[3]}) || !slices.Equal(excluded, []string{keys[0], keys[2]}) {
		t.Errorf("FilterEligible = %q, %q", kept, excluded)
	}
}
