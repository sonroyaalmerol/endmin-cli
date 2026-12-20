package guard

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// Approval asks a person whether a command of high risk or more may run;
// an error says no, and why.
type Approval func(ctx context.Context, command string, assessed shell.Assessment) error

// Asker is a user interface that offers a choice.
type Asker = risk.Asker

const (
	discardRefusal = "[discard-guard] `%s` discards uncommitted changes, which may be the user's own work: refused. Undo your own edits with edit_file, and leave changes you did not make alone."
	riskRefusal    = "[risk] this command is %s risk and needs the user's approval, which this worker cannot ask for:\n%s\nDo it another way, or leave it out and say in your report what should be run and why."
	riskDenied     = "[risk] the user did not approve this %s risk command:\n%s\nDo not try it another way; ask them what they want instead."
	riskSafer      = "[risk] this command is %s risk:\n%s\n%s"
	riskQuestion   = "Run this command? It is %s risk.\n\n%s\n\n%s"
	optionRun      = "Run it"
	optionDontRun  = "Don't run it"
)

// Allow assesses a command as a whole and decides whether it may run:
// below high risk it does, a Git command that drops uncommitted work never
// does, and the rest needs a person.
func Allow(ctx context.Context, root, agentDir string, dialect shell.Dialect, command string, approve Approval) error {
	where := shell.Where{Root: root}
	var assessed shell.Assessment
	script, err := shell.Parse(dialect, command)
	if err != nil {
		assessed = shell.Assess(dialect, command, where)
	} else {
		if detachesContainer(script) {
			return errors.New(ContainerRefusal)
		}
		for _, c := range script.Calls {
			if strings.EqualFold(c.Name, "agy") {
				return errors.New("the harness runs agy itself. Use the workflow's worker tools and stay on the current task")
			}
		}
		if agentDir != "" && script.ReferencesSettings(where, agentDir) {
			return errors.New("the agent settings database is private. Stay on the current task")
		}
		assessed = script.Assess(where)
	}
	if assessed.Discards != "" {
		return fmt.Errorf(discardRefusal, assessed.Discards)
	}
	if assessed.Level < risk.High {
		return nil
	}
	if approve == nil {
		return fmt.Errorf(riskRefusal, assessed.Level, assessed.Reasons())
	}
	return approve(ctx, command, assessed)
}

// Ask is the approval that puts the question to the user, marked with
// the risk of the command so that /afk keeps to its limit.
func Ask(ui Asker) Approval {
	return func(ctx context.Context, command string, assessed shell.Assessment) error {
		question := fmt.Sprintf(riskQuestion, assessed.Level, "```\n"+command+"\n```", assessed.Reasons())
		verdict := risk.Ask(ctx, ui, assessed.Level, question, optionRun, optionDontRun)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case verdict == risk.Approved:
			return nil
		case verdict == risk.SaferWanted:
			return fmt.Errorf(riskSafer, assessed.Level, assessed.Reasons(), risk.SaferWay)
		}
		return fmt.Errorf(riskDenied, assessed.Level, assessed.Reasons())
	}
}
