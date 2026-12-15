package settings

import (
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func (s *Store) SkillRoots() []string {
	if s != nil {
		roots, err := s.List("skills.roots")
		if err == nil && len(roots) > 0 {
			return roots
		}
	}
	home := ""
	if dir, err := os.UserHomeDir(); err == nil {
		home = dir
	}
	cwd := ""
	if dir, err := os.Getwd(); err == nil {
		cwd = dir
	}
	agentDir := ""
	if s != nil {
		agentDir = s.agentDir
	}
	return spec.SkillRoots(agentDir, home, cwd)
}

func (s *Store) SkillAllowlist() []string {
	if s == nil {
		return nil
	}
	items, err := s.List("skills.enabled")
	if err != nil || len(items) == 0 {
		return nil
	}
	return items
}
