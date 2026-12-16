package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// A decision model, such as Clef, answers the classifier's questions with
// probabilities instead of text: its pick is the likeliest answer, and how
// likely it is decides whether the pick counts.

const (
	// routeSure is how likely another workflow must be for a switch to be
	// suggested.
	routeSure = 0.75
	// secretClear and secretSure bound the probability of a secret: below the
	// first the string is ruled out, from the second on it is a secret, in
	// between the user is asked.
	secretClear = 0.3
	secretSure  = 0.5

	decidedReasonFmt = "%s, %.0f%% sure"
)

var errNoDecider = errors.New("this host cannot ask decision models")

func (c *ScopeChecker) decide(ctx context.Context, model, state string, questions ...DecideQuestion) ([]DecideAnswer, error) {
	decider, ok := c.Models.(Decider)
	if !ok {
		return nil, errNoDecider
	}
	provider, id, _ := strings.Cut(model, "/")
	return decider.Decide(ctx, DecideRequest{Provider: provider, Model: id, State: state, Questions: questions})
}

var verdictOptions = [][2]string{
	{string(spec.VerdictAccept), "The output conforms to the stage contract and fits the task."},
	{string(spec.VerdictRevise), "The output does not conform to the contract or does not fit the task; the same stage must be redone."},
	{string(spec.VerdictRecover), "The premise is wrong, so the work must restart from research."},
	{string(spec.VerdictHalt), "The work cannot continue."},
}

func (c *ScopeChecker) judgeDecided(ctx context.Context, model, task string, o spec.StageOutput) (spec.Verdict, string, error) {
	answers, err := c.decide(ctx, model, content(task, o), DecideQuestion{
		Name: "verdict", Type: DecideChoice, Options: verdictOptions,
		Instructions: "Judge whether the saved output of this stage conforms to the stage contract and fits the task.",
	})
	if err != nil {
		return "", "", err
	}
	a := answers[0]
	return spec.Verdict(a.Choice), fmt.Sprintf(decidedReasonFmt, "the decision model chose "+a.Choice, 100*a.Probabilities[a.Choice]), nil
}

func (c *ScopeChecker) checkDecided(ctx context.Context, model, stage, contract, summary string) (bool, string, error) {
	answers, err := c.decide(ctx, model, turnContent(stage, contract, summary), DecideQuestion{
		Name: "in_scope", Type: DecideYesNo,
		Instructions: "Is the agent still working inside its stage contract? Drift is work that belongs to another stage: Research, Design or Plan editing project source files, or Execute redesigning or replanning. Reading, searching, listing and read-only checks are never drift.",
		Yes:          "The recent tool calls are work this stage allows.",
		No:           "The agent left its stage and does work of another one.",
	})
	if err != nil {
		return false, "", err
	}
	yes := answers[0].Yes
	if yes >= 0.5 {
		return true, fmt.Sprintf(decidedReasonFmt, "in scope", 100*yes), nil
	}
	return false, fmt.Sprintf(decidedReasonFmt, "the agent does work of another stage", 100*(1-yes)), nil
}

func (c *ScopeChecker) routeDecided(ctx context.Context, model, task, current string, choices []RouteChoice) (routePick, string, error) {
	options := make([][2]string, len(choices))
	for i, choice := range choices {
		options[i] = [2]string{choice.Name, strings.TrimSpace(choice.Description)}
	}
	answers, err := c.decide(ctx, model, routeContent(task, current, choices), DecideQuestion{
		Name: "workflow", Type: DecideChoice, Options: options,
		Instructions: "Which workflow type is best suited to carry out the request? Keep the current type unless another one clearly fits better.",
	})
	if err != nil {
		return routePick{}, "", err
	}
	a := answers[0]
	p := a.Probabilities[a.Choice]
	return routePick{name: a.Choice, confident: p >= routeSure}, fmt.Sprintf(decidedReasonFmt, "it fits "+a.Choice, 100*p), nil
}

func (c *ScopeChecker) secretsDecided(ctx context.Context, model string, cases []SecretCase) ([]SecretRuling, error) {
	questions := make([]DecideQuestion, len(cases))
	for i, one := range cases {
		questions[i] = DecideQuestion{
			Name: fmt.Sprintf("case_%d", one.ID), Type: DecideYesNo,
			Instructions: fmt.Sprintf("Is ‹THE STRING› of case %d a secret: a password, key, token or other credential that gives access or must stay private? It is no secret when the context shows a reference to a secret, a placeholder or example, an identifier or setting, a hash of content, a public key, an ID or a version.", one.ID),
			Yes:          "A real credential or private value.",
			No:           "Plainly no secret.",
		}
	}
	answers, err := c.decide(ctx, model, SecretSystemPrompt+"\n\n"+secretContent(cases), questions...)
	if err != nil {
		return nil, err
	}
	rulings := make([]SecretRuling, len(cases))
	for i, a := range answers {
		ruling := "unsure"
		switch {
		case a.Yes < secretClear:
			ruling = "no"
		case a.Yes >= secretSure:
			ruling = "yes"
		}
		rulings[i] = SecretRuling{ID: cases[i].ID, Secret: ruling, Reason: fmt.Sprintf("a secret with probability %.2f", a.Yes)}
	}
	return rulings, nil
}
