package worker

import (
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"os"
	"path/filepath"
	"strings"
)

func (d Deps) selectSkills(prompt, cwd string) (spec.SkillSelection, []string) {
	cfg := d.Config.Models
	if cfg.SkillsConfig().Mode == spec.SkillsOff {
		return spec.SkillSelection{Source: spec.SkillSourceOff}, nil
	}
	roots := d.skillRoots(cwd)
	all := spec.SkillDiscover(roots)
	return spec.SkillSelect(prompt, all, cfg.SkillsConfig()), roots
}

func (d Deps) skillRoots(cwd string) []string {
	if d.Config.Skills != nil {
		return d.Config.Skills.SkillRoots()
	}
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	return spec.SkillRoots(d.Store.AgentDir, home, repoRoot(cwd))
}

func repoRoot(cwd string) string {
	dir := cwd
	for dir != "" {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}

func skillText(sel spec.SkillSelection, access spec.SkillAccess) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return SkillBlockPrefix + spec.SkillBlockIndex(sel.Skills, access)
	}
	return SkillBlockPrefix + spec.SkillBlock(sel.Skills, access)
}

func skillNote(sel spec.SkillSelection) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return fmt.Sprintf(SkillFullNoteFmt, len(sel.Skills), sel.Source)
	}
	names := make([]string, 0, len(sel.Skills))
	for _, skill := range sel.Skills {
		names = append(names, skill.Name)
	}
	return fmt.Sprintf(SkillNoteFmt, strings.Join(names, ", "), sel.Source)
}
