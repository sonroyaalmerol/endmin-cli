package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/coding"
)

// CmdSwitchWorkflow is the slash command that moves the session to another
// workflow type: /switch-workflow <type>, or a list to pick from without one.
const CmdSwitchWorkflow = "switch-workflow"

var (
	ErrSwitchDuringRun = errors.New("workflow: a run is in progress; let it finish or stop it before switching workflows")
	ErrSwitchDuringJob = errors.New("workflow: a worker is still running; wait for it before switching workflows")
)

const (
	switchedFmt       = "Switched to the %s workflow. A new session started with its tools and instructions."
	alreadyFmt        = "Already in the %s workflow."
	onlyTypeFmt       = "The %s workflow is the only one available."
	pickTypeTitle     = "Switch to which workflow?"
	suggestTitleFmt   = "This request fits the %s workflow better: %s\nSwitch from the %s workflow?"
	suggestSwitchFmt  = "Switch to %s"
	suggestStayFmt    = "Stay in %s"
	routeMinimumWords = 4
)

// workflowRouter picks the workflow type that best fits a request; see
// llm.ScopeChecker.Route.
type workflowRouter interface {
	Route(ctx context.Context, task, current string, choices []llm.RouteChoice) (string, string, error)
}

// switchWorkflow moves the session to the workflow type named name. It runs
// on the queue loop between turns, refuses while a run or worker is active,
// and starts a fresh agent session so the new type's prompt and tools apply.
func (h *Host) switchWorkflow(ctx context.Context, name string) error {
	wt, err := LookupType(name)
	if err != nil {
		return err
	}
	if wt.Name == h.driver.typeName() {
		h.Notify("info", fmt.Sprintf(alreadyFmt, wt.Title))
		return nil
	}
	if h.sess.state().Live {
		return ErrSwitchDuringRun
	}
	if h.jobs.pending() != nil {
		return ErrSwitchDuringJob
	}
	driver, err := h.newDriver(wt)
	if err != nil {
		return err
	}
	closeErr := h.useType(wt, driver).Close()
	if _, err := h.NewSession(ctx, coding.NewSessionSpec{}); err != nil {
		return errors.Join(closeErr, err)
	}
	h.driver.OnSessionStart(ctx)
	h.Notify("info", fmt.Sprintf(switchedFmt, wt.Title))
	return closeErr
}

// switchWorkflowCommand runs /switch-workflow. Without a type it lets the user
// pick one.
func (h *Host) switchWorkflowCommand(ctx context.Context, args string) error {
	name := strings.TrimSpace(args)
	if name != "" {
		return h.switchWorkflow(ctx, name)
	}
	types := Types()
	current := h.driver.typeName()
	if len(types) < 2 {
		h.Notify("info", fmt.Sprintf(onlyTypeFmt, titleOf(current)))
		return nil
	}
	options := make([]string, 0, len(types))
	for _, t := range types {
		label := t.Name
		if t.Name == current {
			label += " (current)"
		}
		options = append(options, label)
	}
	answer, ok := h.Select(ctx, pickTypeTitle, options)
	if !ok {
		return nil
	}
	return h.switchWorkflow(ctx, strings.TrimSuffix(answer, " (current)"))
}

// shouldRoute says whether a typed prompt is worth asking the classifier
// about: there is another type to move to, someone to ask, no run to
// interrupt, and enough words to judge.
func (h *Host) shouldRoute(text string) bool {
	trimmed := strings.TrimSpace(text)
	return len(Types()) > 1 &&
		h.HasUI() &&
		!strings.HasPrefix(trimmed, "/") &&
		len(strings.Fields(trimmed)) >= routeMinimumWords &&
		!h.sess.state().Live
}

// routeInput asks the classifier whether another workflow type fits text
// better, offers the switch when it does, and then delivers text as typed.
// A type the user turned down is not offered again in this session.
func (h *Host) routeInput(ctx context.Context, text, deliverAs string) {
	current := h.driver.typeName()
	pick, reason, err := h.workflowRouter().Route(ctx, text, current, routeChoices())
	if err == nil && pick != current && !h.declinedTypes[pick] {
		switchTo := fmt.Sprintf(suggestSwitchFmt, titleOf(pick))
		answer, ok := h.Select(ctx, fmt.Sprintf(suggestTitleFmt, titleOf(pick), reason, titleOf(current)),
			[]string{switchTo, fmt.Sprintf(suggestStayFmt, titleOf(current))})
		switch {
		case ok && answer == switchTo:
			if err := h.switchWorkflow(ctx, pick); err != nil {
				h.emitError(h.SessionID(), err.Error())
			}
		default:
			h.declinedTypes[pick] = true
		}
	}
	h.deliverInput(ctx, text, deliverAs)
}

func (h *Host) workflowRouter() workflowRouter {
	if h.router == nil {
		h.router = llm.NewScopeChecker(h.opts.Models, h)
	}
	return h.router
}

func routeChoices() []llm.RouteChoice {
	types := Types()
	choices := make([]llm.RouteChoice, 0, len(types))
	for _, t := range types {
		choices = append(choices, llm.RouteChoice{Name: t.Name, Description: t.Description})
	}
	return choices
}

func titleOf(name string) string {
	if t, err := LookupType(name); err == nil && t.Title != "" {
		return t.Title
	}
	return name
}
