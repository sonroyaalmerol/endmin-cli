package modelconfig

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"
)

const (
	DefaultPreset      = "claude"
	defaultMaxNudges   = 2
	maxPresetNudges    = 5
	presetLineBytes    = 1000
	presetKickoffBytes = 4096
	defaultNudgeFmt    = "The {stage} stage is not finished. Continue autonomously; do not wait for the operator. When done, call workflow_handoff with outcome advance, done, or blocked as the stage contract defines."
	strictNudge        = "The {stage} stage is not finished and no handoff was saved. Do not reply with text only: call the next tool now, and finish by calling workflow_handoff with outcome advance, done, or blocked."
)

type Preset struct {
	Name         string   `json:"name"`
	Match        []string `json:"match,omitempty"`
	KickoffExtra []string `json:"kickoffExtra,omitempty"`
	Nudge        string   `json:"nudge,omitempty"`
	MaxNudges    *int     `json:"maxNudges,omitempty"`
	LenientArgs  bool     `json:"lenientArgs,omitempty"`
	IntentVerbs  []string `json:"intentVerbs,omitempty"`
}

func BuiltinPresets() []Preset {
	family := func(name string, match []string, lines ...string) Preset {
		return Preset{Name: name, Match: match, KickoffExtra: lines, Nudge: strictNudge, MaxNudges: new(3), LenientArgs: true}
	}
	return []Preset{
		{Name: DefaultPreset, Match: []string{"anthropic/*", "*claude*"}},
		family("deepseek", []string{"deepseek/*", "*deepseek*"},
			"Act only through real tool calls; never write a tool call as JSON or prose.",
			"Keep your reasoning out of the reply.",
			"This stage is unfinished until workflow_handoff succeeds.",
			"Never end a turn with only a plan; take the next action."),
		family("openweights", []string{"*qwen*", "*kimi*", "*moonshot*", "*glm*", "*zhipu*", "*gpt-oss*", "*minimax*", "*mimo*", "*llama*", "*mistral*"},
			"Emit tool calls only through the tool interface, with no prose around them.",
			"Use enum values exactly in lowercase: advance, fast, done, blocked, and stage names research, design, plan, execute.",
			"Finish by calling workflow_handoff."),
		family("openai", []string{"openai/*", "*/gpt-*", "*/o1*", "*/o3*", "*/o4*"},
			"Do not ask the operator for confirmation or permission.",
			"When unsure, take the safest option, record it in the handoff, and continue."),
		family("google", []string{"google/*", "*gemini*"},
			"A summary is not completion.", "Always finish by calling workflow_handoff.", "The stage contract's do-not rules are binding."),
	}
}

func globMatch(pattern, s string) bool {
	expr := strings.ReplaceAll(regexp.QuoteMeta(strings.ToLower(pattern)), `\*`, `.*`)
	ok, err := regexp.MatchString("^"+expr+"$", strings.ToLower(s))
	if err != nil {
		return false
	}
	return ok
}

func (c Config) PresetFor(provider, id string) Preset {
	builtins := BuiltinPresets()
	fallback := builtins[0]
	shadowed := map[string]bool{}
	matches := func(p Preset) bool {
		if provider == "" && id == "" {
			return false
		}
		for _, pat := range p.Match {
			if globMatch(pat, provider+"/"+id) {
				return true
			}
		}
		return false
	}
	for _, p := range c.Presets {
		if len(p.Match) == 0 {
			for _, b := range builtins {
				if b.Name == p.Name {
					p.Match = b.Match
					break
				}
			}
		}
		if matches(p) {
			return p
		}
		shadowed[p.Name] = true
		if p.Name == DefaultPreset {
			fallback = p
		}
	}
	for _, p := range builtins {
		if !shadowed[p.Name] && matches(p) {
			return p
		}
	}
	return fallback
}

func (p Preset) Nudges() int {
	if p.MaxNudges != nil {
		return *p.MaxNudges
	}
	return defaultMaxNudges
}
func (p Preset) NudgeText(stage string) string {
	return strings.ReplaceAll(cmp.Or(p.Nudge, defaultNudgeFmt), "{stage}", stage)
}

var intentVerbRE = regexp.MustCompile(`^[a-z][a-z-]{1,30}$`)

func validatePresets(ps []Preset) error {
	builtin := map[string]bool{}
	for _, p := range BuiltinPresets() {
		builtin[p.Name] = true
	}
	seen := map[string]bool{}
	for _, p := range ps {
		invalid := func(reason string) error { return fmt.Errorf("presets: %q: %s", p.Name, reason) }
		if strings.TrimSpace(p.Name) == "" || seen[p.Name] {
			return invalid("name must be non-empty and unique")
		}
		seen[p.Name] = true
		if !builtin[p.Name] && len(p.Match) == 0 {
			return invalid("match is required")
		}
		for _, pat := range p.Match {
			if strings.TrimSpace(pat) == "" {
				return invalid("empty match pattern")
			}
		}
		if p.Nudges() < 0 || p.Nudges() > maxPresetNudges {
			return invalid("maxNudges must be 0..5")
		}
		total := 0
		for _, line := range p.KickoffExtra {
			if strings.TrimSpace(line) == "" || len(line) > presetLineBytes {
				return invalid("invalid kickoffExtra line")
			}
			total += len(line)
		}
		if total > presetKickoffBytes {
			return invalid("kickoffExtra exceeds 4096 bytes")
		}
		if len(p.Nudge) > presetLineBytes {
			return invalid("nudge exceeds 1000 bytes")
		}
		for _, verb := range p.IntentVerbs {
			if !intentVerbRE.MatchString(verb) {
				return invalid("invalid intent verb: " + verb)
			}
		}
	}
	return nil
}
