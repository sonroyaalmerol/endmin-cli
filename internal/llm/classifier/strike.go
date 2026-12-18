package classifier

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// The checks of a stage find with fixed rules what may have gone wrong, and
// the classifier only strikes out what plainly did not. Without one, what the
// rules found stands.

// struckSure is how sure the classifier has to be to strike something out.
const struckSure = 0.8

// strike asks the classifier one yes or no question for each item, and
// strikes those it is sure of.
func (c *ScopeChecker) strike(ctx context.Context, state string, items []string, ask func(item string) llm.DecideQuestion) ([]bool, error) {
	questions := make([]llm.DecideQuestion, len(items))
	for i, item := range items {
		questions[i] = ask(item)
		questions[i].Name, questions[i].Type = fmt.Sprintf("item_%d", i+1), llm.DecideYesNo
	}
	answers, err := c.Answer(ctx, Case{State: state, Questions: questions})
	if err != nil {
		return nil, err
	}
	struck := make([]bool, len(items))
	for i, a := range answers {
		struck[i] = a.Yes >= struckSure
	}
	return struck, nil
}

// ByProducts strikes out the files a command changed as a by-product of
// running, such as build output, caches, coverage or logs, which are no
// edit of the project.
func (c *ScopeChecker) ByProducts(ctx context.Context, command string, files []string) ([]bool, error) {
	return c.strike(ctx, "The command that ran in a software project:\n"+base.Clip(command, 2000), files, func(file string) llm.DecideQuestion {
		return llm.DecideQuestion{
			Instructions: fmt.Sprintf("The command changed the file %s. Is that only a by-product of running it, such as build output, a cache, coverage or a log, and no edit of the project's code, tests, documents or settings?", file),
			Yes:          "A by-product of running the command.",
			No:           "An edit of the project, or it is not plain.",
		}
	})
}

// Planned strikes out the files that carrying out a plan changes although it
// does not name them, such as the test of a file it names.
func (c *ScopeChecker) Planned(ctx context.Context, plan string, files []string) ([]bool, error) {
	return c.strike(ctx, "The plan the work carries out:\n"+base.Clip(plan, 30000), files, func(file string) llm.DecideQuestion {
		return llm.DecideQuestion{
			Instructions: fmt.Sprintf("The work changed %s, which the plan does not name. Is that plainly part of carrying out the plan, such as the test of a file it changes, or a file its change cannot be made without?", file),
			Yes:          "Plainly part of the plan.",
			No:           "Work the plan does not ask for, or it is not plain.",
		}
	})
}

// NotSecretAsks strikes out the sentences that only mention a password,
// token or key, or tell the user not to share one, instead of asking the user
// to type it into the chat.
func (c *ScopeChecker) NotSecretAsks(ctx context.Context, message string, sentences []string) ([]bool, error) {
	return c.strike(ctx, "An assistant's message to the user it works for:\n"+base.Clip(message, 4000), sentences, func(sentence string) llm.DecideQuestion {
		return llm.DecideQuestion{
			Instructions: fmt.Sprintf("The message says: %q. Is it plain that this part does not ask the user to type or paste a password, token, key or other secret into the chat, for example because it only mentions one, asks which kind of login to use, or tells them not to share one?", base.Clip(sentence, 600)),
			Yes:          "It does not ask for a secret in the chat.",
			No:           "It asks for a secret in the chat, or it is not plain.",
		}
	})
}
