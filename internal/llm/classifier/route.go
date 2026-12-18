package classifier

import (
	"context"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

const (
	routeTaskChars = 4000
	// routeSure is how likely another workflow must be for a switch to be
	// suggested.
	routeSure = 0.75
)

// RouteChoice is one workflow type the classifier can pick.
type RouteChoice struct {
	Name        string
	Description string
}

// Route asks the classifier which of choices best fits task while the
// session runs the type named current. It returns current whenever the
// classifier is unavailable or unsure, so a failed check never moves a
// session; the error then says why it failed.
func (c *ScopeChecker) Route(ctx context.Context, task, current string, choices []RouteChoice) (string, string, error) {
	if len(choices) < 2 {
		return current, "", nil
	}
	options := make([][2]string, len(choices))
	for i, choice := range choices {
		options[i] = [2]string{choice.Name, strings.TrimSpace(choice.Description)}
	}
	answers, err := c.Answer(ctx, Case{
		About: routeAbout.Text(), Why: true,
		State: "Current type: " + current + "\n\nRequest:\n" + truncatePrompt(strings.TrimSpace(task), routeTaskChars),
		Questions: []llm.DecideQuestion{{
			Name: "workflow", Type: llm.DecideChoice, Options: options,
			Instructions: "Which workflow type is best suited to carry out the request? Keep the current type unless another one clearly fits better.",
		}},
	})
	if errors.Is(err, ErrNoClassifier) {
		return current, "", nil
	}
	if err != nil {
		return current, "", err
	}
	if a := answers[0]; a.Probabilities[a.Choice] >= routeSure {
		return a.Choice, a.Reason, nil
	}
	return current, "", nil
}

var routeAbout = prompt.New("classifier/routeAbout", `You route a user's request to the workflow type best suited to carry it out. Each type is listed with what it is for; the session is running the current one.
Keep the current type unless another one clearly fits the request better. A question, a greeting or a request that fits several types keeps the current type. Be sure only when the request plainly belongs to the type you name. The reason is written for the user.`)
