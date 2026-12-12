package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
)

func (d Deps) selectSkills(prompt, cwd string) (skills.Selection, []string) {
	cfg := d.Config.Models
	if cfg.SkillsConfig().Mode == modelconfig.SkillsOff {
		return skills.Selection{Source: skills.SourceOff}, nil
	}
	roots := d.skillRoots(cwd)
	all := skills.Discover(roots)
	return skills.Select(prompt, all, cfg.SkillsConfig()), roots
}

func (d Deps) skillRoots(cwd string) []string {
	if d.Config.Skills != nil {
		return d.Config.Skills.SkillRoots()
	}
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	return skills.Roots(d.Store.AgentDir, home, repoRoot(cwd))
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

func skillText(sel skills.Selection, access skills.Access) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return SkillBlockPrefix + skills.BlockIndex(sel.Skills, access)
	}
	return SkillBlockPrefix + skills.Block(sel.Skills, access)
}

func skillNote(sel skills.Selection) string {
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
