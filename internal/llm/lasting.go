package llm

import (
	"context"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// ErrNoDecisionModel says the classifier role holds no decision model.
var ErrNoDecisionModel = errors.New("no decision model is configured for the classifier")

// lastingSure is the probability from which a message is worth a closer look.
// With Clef, plain tasks and questions score below 0.1, and preferences, rules
// and adjustments above 0.4.
const lastingSure = 0.2

// Lasting asks the classifier's decision model whether a message of the user
// says something that should outlive the task at hand. before is what was said
// before it, as an adjustment means nothing on its own.
func (c *ScopeChecker) Lasting(ctx context.Context, before, message string) (bool, error) {
	state := "The user's message to their coding and operations assistant:\n\n" + message
	if before != "" {
		state = "The conversation before:\n\n" + before + "\n\n" + state
	}
	answers, err := c.decideAny(ctx, state, DecideQuestion{
		Name: "lasting", Type: DecideYesNo,
		Instructions: "Does the user's message, beside any task it gives, show something the assistant should still know and follow in later sessions?",
		Yes:          "It states or shows a preference or taste, such as by adjusting or rejecting how something was made; or a standing rule, a correction of how the assistant works, a decision that binds later work, or a fact about the user's systems or setup.",
		No:           "It only asks a question, gives a task or reports a bug, pastes output or an error, or answers about the task at hand.",
	})
	if err != nil {
		return false, err
	}
	return answers[0].Yes >= lastingSure, nil
}

// MemoryRuling is what the decision model says of a proposed memory.
type MemoryRuling struct {
	// Keep and Known are the probabilities that it is worth keeping, and that
	// the existing memories say it already.
	Keep, Known float64
	// User says it holds in every project, and not only in this one.
	User     bool
	Category string
}

// MemoryCase is what a ruling on memories is about.
type MemoryCase struct {
	Project string
	Before  string // the conversation before
	Said    string // what the user said
	Known   []string
	// Categories are those a memory can have, each with what it is about.
	Categories [][2]string
	Proposed   []string
}

// JudgeMemories has the decision model check what another model wants to
// remember: whether it is worth it and new, and where it belongs.
func (c *ScopeChecker) JudgeMemories(ctx context.Context, m MemoryCase) ([]MemoryRuling, error) {
	var state base.TextBuffer
	state.Addf("A user works with a coding and operations assistant on the project in %s.\n", m.Project)
	if m.Before != "" {
		state.Add("\nThe conversation before:\n" + m.Before + "\n")
	}
	state.Add("\nThe user said:\n" + m.Said + "\n\nWhat the assistant remembers already:\n")
	if len(m.Known) == 0 {
		state.Add("(nothing)\n")
	}
	for _, text := range m.Known {
		state.Add("- " + text + "\n")
	}
	state.Add("\nNotes proposed for later sessions:\n")
	const each = 4
	questions := make([]DecideQuestion, 0, each*len(m.Proposed))
	for i, text := range m.Proposed {
		n := i + 1
		state.Addf("Note %d: %s\n", n, text)
		questions = append(questions, DecideQuestion{
			Name: fmt.Sprintf("keep_%d", n), Type: DecideYesNo,
			Instructions: fmt.Sprintf("Should the assistant still follow or know note %d in later sessions?", n),
			Yes:          "What the user said shows it, and it stays true after the current task: a preference or taste, a rule, a correction, a lasting decision, or a fact about their systems.",
			No:           "It restates the current task or a wish that is over once it is done, it claims more than the user's words show, or any expert knows it anyway.",
		}, DecideQuestion{
			Name: fmt.Sprintf("known_%d", n), Type: DecideYesNo,
			Instructions: fmt.Sprintf("Does one of the things the assistant remembers already say everything note %d says?", n),
			Yes:          "It is already remembered, if in other words.",
			No:           "It is new, adds something, or changes what is remembered.",
		}, DecideQuestion{
			Name: fmt.Sprintf("scope_%d", n), Type: DecideChoice,
			Instructions: fmt.Sprintf("Tomorrow the user opens an unrelated project. Does note %d still apply there?", n),
			Options: [][2]string{
				{"project", "No: it is about this project, such as its code, features, design, conventions, releases or servers."},
				{"user", "Yes: it is about the user, such as their taste, their way of working, or their own machines and accounts."},
			},
		}, DecideQuestion{
			Name: fmt.Sprintf("category_%d", n), Type: DecideChoice, Options: m.Categories,
			Instructions: fmt.Sprintf("What is note %d about?", n),
		})
	}
	answers, err := c.decideAny(ctx, state.String(), questions...)
	if err != nil {
		return nil, err
	}
	out := make([]MemoryRuling, len(m.Proposed))
	for i := range out {
		a := answers[each*i:]
		out[i] = MemoryRuling{Keep: a[0].Yes, Known: a[1].Yes, User: a[2].Choice == "user", Category: a[3].Choice}
	}
	return out, nil
}

// decideAny asks the first decision model of the classifier that answers.
func (c *ScopeChecker) decideAny(ctx context.Context, state string, questions ...DecideQuestion) ([]DecideAnswer, error) {
	err := ErrNoDecisionModel
	for _, model := range c.list() {
		if !IsDecisionModel(model) {
			continue
		}
		var answers []DecideAnswer
		if answers, err = c.decideWithin(ctx, model, state, questions); err == nil {
			return answers, nil
		}
	}
	return nil, err
}

func (c *ScopeChecker) decideWithin(ctx context.Context, model, state string, questions []DecideQuestion) ([]DecideAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	return c.decide(ctx, model, state, questions...)
}
