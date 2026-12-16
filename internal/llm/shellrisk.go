package llm

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
)

// ShellApproval asks a person whether a command of high risk or more may run;
// an error says no, and why.
type ShellApproval func(ctx context.Context, command string, assessed shell.Assessment) error

// Asker is a user interface that offers a choice.
type Asker interface {
	Select(ctx context.Context, title string, options []string) (string, bool)
}

const (
	discardRefusal = "[discard-guard] `%s` discards uncommitted changes, which may be the user's own work: refused. Undo your own edits with edit_file, and leave changes you did not make alone."
	riskRefusal    = "[risk] this command is %s risk and needs the user's approval, which this worker cannot ask for:\n%s\nDo it another way, or leave it out and say in your report what should be run and why."
	riskDenied     = "[risk] the user did not approve this %s risk command:\n%s\nDo not try it another way; ask them what they want instead."
	riskQuestion   = "Run this command? It is %s risk.\n\n%s\n\n%s"
	optionRun      = "Run it"
	optionDontRun  = "Don't run it"
)

// allowShell assesses a command as a whole and decides whether it may run:
// below high risk it does, a Git command that drops uncommitted work never
// does, and the rest needs a person.
func (w workspace) allowShell(ctx context.Context, command string) error {
	assessed := shell.Assess(shellDialect(), command, shell.Where{Root: w.root})
	if assessed.Discards != "" {
		return fmt.Errorf(discardRefusal, assessed.Discards)
	}
	if assessed.Level < risk.High {
		return nil
	}
	if w.approve == nil {
		return fmt.Errorf(riskRefusal, assessed.Level, assessed.Reasons())
	}
	return w.approve(ctx, command, assessed)
}

// AskShell is the approval that puts the question to the user, marked with
// the risk of the command so that /afk keeps to its limit.
func AskShell(ui Asker) ShellApproval {
	return func(ctx context.Context, command string, assessed shell.Assessment) error {
		question := fmt.Sprintf(riskQuestion, assessed.Level, "```\n"+command+"\n```", assessed.Reasons())
		answer, ok := ui.Select(risk.With(ctx, assessed.Level), question, []string{optionRun, optionDontRun})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !ok || answer != optionRun {
			return fmt.Errorf(riskDenied, assessed.Level, assessed.Reasons())
		}
		return nil
	}
}
