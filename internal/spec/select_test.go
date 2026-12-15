package spec

import (
	"testing"
)

func selectFixtures() []Skill {
	return []Skill{
		{Name: "golang", Description: "Go style, modules and tests", Path: "/skills/golang/SKILL.md", Dir: "/skills/golang"},
		{Name: "react", Description: "React components and hooks", Path: "/skills/react/SKILL.md", Dir: "/skills/react"},
		{Name: "sql-schema", Description: "SQL tables and migrations", Path: "/skills/sql-schema/SKILL.md", Dir: "/skills/sql-schema"},
	}
}

func TestSelectRanksLexicallyInEveryMode(t *testing.T) {
	all := selectFixtures()
	prompt := "golang react sql schema work"
	cands := SkillLexical(prompt, all, selectCandidates)
	if len(cands) < 2 {
		t.Fatalf("fixtures must match the prompt: %v", names(cands))
	}
	for _, mode := range []string{"", SkillsAuto, SkillsLexical} {
		sel := SkillSelect(prompt, all, SkillsConfig{Mode: mode, Max: 2})
		if sel.Source != SkillSourceFallback || sel.Full {
			t.Fatalf("mode %q selection = %+v", mode, sel)
		}
		if len(sel.Skills) != 2 || sel.Skills[0].Name != cands[0].Name || sel.Skills[1].Name != cands[1].Name {
			t.Fatalf("mode %q skills = %v, want %v", mode, names(sel.Skills), names(cands[:2]))
		}
	}
	sel := SkillSelect(prompt, all, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if len(sel.Skills) != len(cands) {
		t.Fatalf("skills = %v, want %v", names(sel.Skills), names(cands))
	}
}

func TestSelectOffAndEmpty(t *testing.T) {
	all := selectFixtures()
	off := SkillSelect("golang work", all, SkillsConfig{Mode: SkillsOff, Max: 5})
	if off.Source != SkillSourceOff || off.Full || len(off.Skills) != 0 {
		t.Fatalf("off = %+v", off)
	}
	empty := SkillSelect("work", nil, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if empty.Source != SkillSourceOff || empty.Full || len(empty.Skills) != 0 {
		t.Fatalf("no installed skills = %+v", empty)
	}
}

func TestSelectFullIndexWithoutMatches(t *testing.T) {
	all := selectFixtures()
	full := SkillSelect("zzz qqq", all, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if full.Source != SkillSourceFallback || !full.Full || len(full.Skills) != len(all) {
		t.Fatalf("a prompt without matches gets the full index: %+v", full)
	}
}

func TestSelectHonorsTheMax(t *testing.T) {
	all := selectFixtures()
	sel := SkillSelect("golang react sql schema work", all, SkillsConfig{Mode: SkillsAuto, Max: 1})
	if len(sel.Skills) != 1 {
		t.Fatalf("max=1 skills = %v", names(sel.Skills))
	}
	sel = SkillSelect("golang react sql schema work", all, SkillsConfig{Mode: SkillsAuto, Max: 0})
	if len(sel.Skills) != len(SkillLexical("golang react sql schema work", all, selectCandidates)) {
		t.Fatalf("max=0 skills = %v, want no cap", names(sel.Skills))
	}
}
