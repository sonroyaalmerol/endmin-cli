package spec

const (
	selectCandidates    = 12
	SkillSourceFallback = "fallback"
	SkillSourceOff      = "off"
)

type SkillSelection struct {
	Skills []Skill
	Full   bool
	Source string
}

func SkillSelect(prompt string, all []Skill, sc SkillsConfig) SkillSelection {
	if sc.Mode == SkillsOff || len(all) == 0 {
		return SkillSelection{Source: SkillSourceOff}
	}
	cands := SkillLexical(prompt, all, selectCandidates)
	if len(cands) > 0 {
		return SkillSelection{Skills: limitSkills(cands, sc.Max), Source: SkillSourceFallback}
	}
	return SkillSelection{Skills: all, Full: true, Source: SkillSourceFallback}
}

func limitSkills(list []Skill, max int) []Skill {
	if max <= 0 || max > len(list) {
		return list
	}
	return list[:max]
}
