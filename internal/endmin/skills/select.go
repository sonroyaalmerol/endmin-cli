package skills

import "github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"

const (
	selectCandidates = 12
	SourceFallback   = "fallback"
	SourceOff        = "off"
)

type Selection struct {
	Skills []Skill
	Full   bool
	Source string
}

func Select(prompt string, all []Skill, sc modelconfig.Skills) Selection {
	if sc.Mode == modelconfig.SkillsOff || len(all) == 0 {
		return Selection{Source: SourceOff}
	}
	cands := Lexical(prompt, all, selectCandidates)
	if len(cands) > 0 {
		return Selection{Skills: limitSkills(cands, sc.Max), Source: SourceFallback}
	}
	return Selection{Skills: all, Full: true, Source: SourceFallback}
}

func limitSkills(list []Skill, max int) []Skill {
	if max <= 0 || max > len(list) {
		return list
	}
	return list[:max]
}
