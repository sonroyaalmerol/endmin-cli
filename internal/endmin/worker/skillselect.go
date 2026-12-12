package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
)

func (d Deps) selectSkills(ctx context.Context, stage, prompt, cwd string) (router.SkillSelection, []string) {
	cfg := d.Config.Models
	if cfg.SkillsConfig().Mode == modelconfig.SkillsOff {
		return router.SkillSelection{Source: router.SourceOff}, nil
	}
	roots := d.skillRoots(cwd)
	all := skills.Discover(roots)
	var models ports.Models
	if d.Host != nil {
		models = d.Host
	}
	sel := router.SelectSkills(ctx, models, cfg.RouterConfig(), cfg.SkillsConfig(), stage, prompt, all, router.DeciderReady(models, cfg.RouterConfig()))
	return sel, roots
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

func skillText(sel router.SkillSelection, access skills.Access) string {
	if len(sel.Skills) == 0 {
		return ""
	}
	if sel.Full {
		return SkillBlockPrefix + skills.BlockIndex(sel.Skills, access)
	}
	return SkillBlockPrefix + skills.Block(sel.Skills, access)
}

func skillNote(sel router.SkillSelection) string {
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
