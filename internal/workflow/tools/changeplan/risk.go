package changeplan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// Level is how risky a plan is: that of its riskiest step, and at least high,
// as every step changes a live system.
func Level(plan Plan) risk.Level {
	level := risk.High
	for i, step := range plan.Steps {
		for _, command := range []string{step.Run, step.Check, step.Rollback} {
			level = max(level, plan.assess(i, command).Level)
		}
	}
	return level
}

// assess says how risky a command or request of step i is.
func (p Plan) assess(i int, command string) shell.Assessment {
	system := p.system(i)
	if system == nil || strings.TrimSpace(command) == "" {
		return assess(command)
	}
	level, reason := system.Risk(command)
	return shell.Assessment{Level: level, Findings: []shell.Finding{{Level: level, Command: command, Reason: reason}}}
}

// assess reads a command in both dialects, since the plan does not say which
// its target speaks, and keeps the riskier reading.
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

// Risks lists why plan is extremely risky, one entry per step and reason;
// none means a worker may propose it.
func Risks(plan Plan) []string {
	var risks []string
	for i, step := range plan.Steps {
		for _, command := range []string{step.Run, step.Check, step.Rollback} {
			for _, found := range plan.assess(i, command).Findings {
				line := fmt.Sprintf("step %d %s", i+1, found.Reason)
				if found.Level == risk.Extreme && !slices.Contains(risks, line) {
					risks = append(risks, line)
				}
			}
		}
	}
	return risks
}

// WorkerGate refuses extremely risky plans, so a worker hands them to the
// primary model instead of putting them to the user.
func WorkerGate(plan Plan) error {
	risks := Risks(plan)
	if len(risks) == 0 {
		return nil
	}
	return fmt.Errorf("this plan is too risky for a worker to propose (%s). Do not apply it; put the plan, its evidence and these risks in your report under Next, and finish with outcome blocked so the primary model decides", strings.Join(risks, "; "))
}
