package change

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

func Level(c Change) risk.Level {
	level := risk.High
	for _, command := range []string{c.Command, c.Check, c.Rollback} {
		level = max(level, c.assess(command).Level)
	}
	return level
}

func (c Change) assess(command string) shell.Assessment {
	if c.system == nil || strings.TrimSpace(command) == "" {
		return assess(command)
	}
	level, reason := c.system.Risk(command)
	return shell.Assessment{Level: level, Findings: []shell.Finding{{Level: level, Command: command, Reason: reason}}}
}

func assess(command string) shell.Assessment {
	if strings.TrimSpace(command) == "" {
		return shell.Assessment{Level: risk.Low}
	}
	sh := shell.Assess(shell.Sh, command, shell.Where{})
	if ps := shell.Assess(shell.PowerShell, command, shell.Where{}); ps.Level > sh.Level {
		return ps
	}
	return sh
}

func Risks(c Change) []string {
	var risks []string
	for _, command := range []string{c.Command, c.Check, c.Rollback} {
		for _, found := range c.assess(command).Findings {
			if found.Level == risk.Extreme && !slices.Contains(risks, found.Reason) {
				risks = append(risks, found.Reason)
			}
		}
	}
	return risks
}

func WorkerGate(c Change) error {
	risks := Risks(c)
	if len(risks) == 0 {
		return nil
	}
	return fmt.Errorf("this change is too risky for a worker to make (%s). Do not apply it; put the command, its evidence and these risks in the next list of your report, and finish with outcome blocked so the primary model decides", strings.Join(risks, "; "))
}
