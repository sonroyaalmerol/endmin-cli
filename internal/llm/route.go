package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	routeTool            = "submit_workflow"
	routeToolDescription = "Submit the workflow type that best fits the request."
	routeSchemaName      = "workflow_route"
	routeRepairFmt       = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"workflow\":\"<name>\",\"confident\":true|false,\"reason\":\"...\"}."
	routeTaskChars       = 4000

	// RouteSystemPrompt asks the classifier which workflow type fits a request.
	RouteSystemPrompt = `You route a user's request to the workflow type best suited to carry it out. Each type is listed with what it is for; the session is running the current one.
Keep the current type unless another one clearly fits the request better. A question, a greeting or a request that fits several types keeps the current type.
Reply JSON only: {"workflow":"<one of the listed names>","confident":true|false,"reason":"<at most 280 characters, written for the user>"}. Set confident true only when the request plainly belongs to the type you name.`
)

// RouteChoice is one workflow type the classifier can pick.
type RouteChoice struct {
	Name        string
	Description string
}

type routeReply struct {
	Workflow  string `json:"workflow"`
	Confident *bool  `json:"confident"`
	Reason    string `json:"reason"`
}

type routePick struct {
	name      string
	confident bool
}

// Route asks the classifier which of choices best fits task while the
// session runs the type named current. It returns current whenever the
// classifier is unavailable or unsure, so a failed check never moves a
// session; the error then says why it failed.
func (c *ScopeChecker) Route(ctx context.Context, task, current string, choices []RouteChoice) (string, string, error) {
	if c == nil || c.Models == nil || len(choices) < 2 {
		return current, "", nil
	}
	if ctx == nil {
		return "", "", ErrScopeNilContext
	}
	list := c.list()
	if len(list) == 0 {
		return current, "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2)
	defer cancel()
	names := make([]string, 0, len(choices))
	for _, choice := range choices {
		names = append(names, choice.Name)
	}
	schema := routeSchema(names)
	content := routeContent(task, current, choices)
	pick, reason := current, ""
	_, err := FailoverWalk(ctx, FailoverWalkOptions{
		Slot:     ScopeSlot,
		List:     list,
		Runnable: c.Runnable,
		Ledger:   c.ledger(),
		Try: func(model string) error {
			req := c.request(model, RouteSystemPrompt, content, routeSchemaName, schema)
			return c.ask(ctx, func(ctx context.Context) error {
				var got routePick
				var gotReason string
				var err error
				if IsDecisionModel(model) {
					got, gotReason, err = c.routeDecided(ctx, model, task, current, choices)
				} else {
					got, gotReason, err = exchange(c, ctx, req, routeTool, routeToolDescription, routeRepairFmt, parseRoute(names))
				}
				if err == nil && got.confident {
					pick, reason = got.name, gotReason
				}
				return err
			})
		},
	})
	if err != nil {
		return current, "", err
	}
	return pick, reason, nil
}

func routeContent(task, current string, choices []RouteChoice) string {
	lines := make([]string, 0, len(choices))
	for _, choice := range choices {
		lines = append(lines, fmt.Sprintf("- %s: %s", choice.Name, strings.TrimSpace(choice.Description)))
	}
	return strings.Join([]string{
		"Workflow types:\n" + strings.Join(lines, "\n"),
		"Current type: " + current,
		"Request:\n" + ScopeTruncatePrompt(strings.TrimSpace(task), routeTaskChars),
	}, "\n\n")
}

func routeSchema(names []string) string {
	enum, err := json.Marshal(names)
	if err != nil {
		enum = []byte("[]")
	}
	return `{"type":"object","additionalProperties":false,"required":["workflow","confident","reason"],"properties":{"workflow":{"type":"string","enum":` + string(enum) + `},"confident":{"type":"boolean"},"reason":{"type":"string","minLength":1,"maxLength":280}}}`
}

func parseRoute(names []string) func(string) (routePick, string, error) {
	return func(body string) (routePick, string, error) {
		object, ok := firstJSONObject(body)
		if !ok {
			return routePick{}, "", errors.New("the reply holds no JSON object")
		}
		dec := json.NewDecoder(strings.NewReader(object))
		dec.DisallowUnknownFields()
		var parsed routeReply
		if err := dec.Decode(&parsed); err != nil {
			return routePick{}, "", fmt.Errorf("the reply is not the workflow object: %w", err)
		}
		name := strings.TrimSpace(parsed.Workflow)
		if !slices.Contains(names, name) {
			return routePick{}, "", fmt.Errorf("%q is not one of the listed workflow types", name)
		}
		if parsed.Confident == nil {
			return routePick{}, "", errors.New("the workflow object has no confident field")
		}
		reason := strings.TrimSpace(parsed.Reason)
		if reason == "" {
			return routePick{}, "", errors.New("the workflow pick needs a reason")
		}
		if utf8.RuneCountInString(reason) > ScopeReasonMaxRunes {
			return routePick{}, "", fmt.Errorf("the reason is longer than %d characters", ScopeReasonMaxRunes)
		}
		return routePick{name: name, confident: *parsed.Confident}, reason, nil
	}
}
