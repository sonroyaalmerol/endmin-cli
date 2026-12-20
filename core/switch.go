package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// CmdSwitchWorkflow is the slash command that moves the session to another
// workflow type: /switch-workflow <type>, or a list to pick from without one.
const CmdSwitchWorkflow = "switch-workflow"

var (
	ErrSwitchDuringRun = errors.New("workflow: a run is in progress; let it finish or stop it before switching workflows")
	ErrSwitchDuringJob = errors.New("workflow: a worker is still running; wait for it before switching workflows")
)

const (
	switchedFmt       = "Switched to the %s workflow. A new session started with its tools and instructions, and with what was said so far."
	autoSwitchedFmt   = "Using the %s workflow: %s\n/" + CmdSwitchWorkflow + " %s to go back."
	alreadyFmt        = "Already in the %s workflow."
	onlyTypeFmt       = "The %s workflow is the only one available."
	foreignCommandFmt = "/%s is not a command of the %s workflow; use /%s to change workflows"
	pickTypeTitle     = "Switch to which workflow?"
	suggestTitleFmt   = "This request fits the %s workflow better: %s\nSwitch from the %s workflow? A new session starts there and is told what was said here."
	suggestSwitchFmt  = "Switch to %s"
	suggestStayFmt    = "Stay in %s"
	confirmTitleFmt   = "%s is still working. Stop it and switch to %s?"
	confirmCarryFmt   = "Stop, and continue this request in %s"
	confirmSwitchFmt  = "Stop, and switch without the request"
	typeOptionFmt     = "%s: %s"
	routeFailedFmt    = "Could not check which workflow fits, so this stays in %s: %s\nUse /%s to change it."
	routeStatusKey    = "workflow-route"
	routeStatusText   = "choosing the workflow…"
	// routeMinimumWords is the shortest later prompt worth a classifier call;
	// shorter ones are answers such as "yes" or "go on".
	routeMinimumWords = 3
)

// workflowRouter picks the workflow type that best fits a request; see
// classifier.ScopeChecker.Route.
type workflowRouter interface {
	Route(ctx context.Context, task, current string, choices []classifier.RouteChoice) (string, string, error)
}

// WorkflowInfo is the workflow type a session runs, as EventWorkflowUpdate
// reports it.
type WorkflowInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

func (h *Host) emitWorkflow() {
	name := h.driver.TypeName()
	h.emit(EventWorkflowUpdate, h.SessionID(), WorkflowInfo{Name: name, Title: titleOf(name)})
}

func (h *Host) typeHasCommand(name string) bool {
	return slices.ContainsFunc(h.describe().Commands, func(c adapter.CommandSpec) bool { return c.Name == name })
}

// startTask begins the session's first message. Nothing is lost by moving
// now, so when another workflow type clearly fits better the session switches
// without asking and says why. A type with a run command starts a run; one
// without answers the message directly.
func (h *Host) startTask(ctx context.Context, text string, images []llm.Image) error {
	h.setRequest(text)
	h.emitUserImages(images)
	// The first session started before anyone could be asked; it has said
	// nothing yet, so starting again costs nothing.
	if h.guide.SettleTrust(ctx) {
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{}); err != nil {
			return err
		}
	}
	skill := false
	if prompt, ok := h.guide.SkillPrompt(text); ok {
		text, skill = prompt, true
	}
	// Settled before the classifier and the run store get the text, while the
	// source can still be named.
	text = h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
	current := h.driver.TypeName()
	if !h.opts.TypeChosen && !skill && h.canRoute(text) {
		if pick, reason := h.route(ctx, text); pick != current {
			if err := h.switchWorkflow(ctx, pick, false); err != nil {
				h.Notify(LevelWarning, err.Error())
			} else {
				h.Notify(LevelInfo, fmt.Sprintf(autoSwitchedFmt, titleOf(pick), reason, current))
			}
		}
	}
	// A run starts from text alone; a message with images is answered as one,
	// and the model starts a run itself when it takes one.
	if h.typeHasCommand(coding.CmdWorkflow) && len(images) == 0 {
		return h.runCommand(ctx, coding.CmdWorkflow, text)
	}
	h.queue.RecordSent(text)
	return h.turnWith(ctx, text, images)
}

// switchWorkflow moves the session to the workflow type named name. It runs
// on the queue loop between turns and starts a fresh agent session so the new
// type's prompt and tools apply. It refuses while a run or worker is active
// unless the user agreed to end it. When the new session cannot start, the
// session stays in the type it was in.
func (h *Host) switchWorkflow(ctx context.Context, name string, endRun bool) error {
	wt, err := LookupType(name)
	if err != nil {
		return err
	}
	previous := h.driver.TypeName()
	if wt.Name == previous {
		return nil
	}
	if !endRun {
		if h.sess.state().Live {
			return ErrSwitchDuringRun
		}
		if h.jobs.Pending() != nil {
			return ErrSwitchDuringJob
		}
	}
	oldType, err := LookupType(previous)
	if err != nil {
		return err
	}
	driver, err := h.newDriver(wt)
	if err != nil {
		return err
	}
	title := titleOf(previous)
	carried := h.said.Carry(title) + conversation.Handover(ctx, title, h.opts.Cwd, h.opts.Env, h.driver.Current())
	before := h.carried.Swap(&carried)
	old := h.useType(wt, driver)
	// Frontends drop the old type's stage and status on this event, so it
	// goes out before the new session reports its own.
	h.emitWorkflow()
	if err := h.restartRuntimes(ctx); err != nil {
		h.log.Warn("workflow: stop the agent before switching", "error", err)
	}
	if _, err := h.NewSession(ctx, spec.NewSessionSpec{}); err != nil {
		h.carried.Store(before)
		failed := h.useType(oldType, old)
		h.emitWorkflow()
		_, backErr := h.NewSession(ctx, spec.NewSessionSpec{})
		return errors.Join(err, backErr, failed.Close())
	}
	h.driver.OnSessionStart(ctx)
	return old.Close()
}

// finishSwitch carries out a switch the user agreed to, and hands request to
// the new type when there is one.
func (h *Host) finishSwitch(ctx context.Context, name, request string) error {
	previous := h.driver.TypeName()
	if err := h.switchWorkflow(ctx, name, true); err != nil {
		return err
	}
	// The user left that type on purpose, so do not offer to go back to it.
	h.declinedTypes[previous] = true
	delete(h.declinedTypes, name)
	h.Notify("success", fmt.Sprintf(switchedFmt, titleOf(name)))
	if request != "" {
		h.deliverInput(ctx, request, DeliverAsFollowUp)
	}
	return nil
}

// requestSwitch answers /switch-workflow. It runs beside the queue loop, so
// the question shows at once even in the middle of a turn; the switch itself
// is queued. A second request while the first is on screen is ignored.
// askedWorkflow is a message that only names a workflow, such as "ops
// workflow" or "switch to the coding workflow".
var askedWorkflow = regexp.MustCompile(`(?i)^\s*(?:(?:switch|change|go|move)(?: over)? to |use )?(?:the )?([a-z][a-z0-9-]*) (?:workflow|mode)\s*[.!]?\s*$`)

// workflowAsked is the workflow a message that only names one asks for.
func workflowAsked(text string) (string, bool) {
	match := askedWorkflow.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	wt, err := LookupType(strings.ToLower(match[1]))
	if err != nil {
		return "", false
	}
	return wt.Name, true
}

func (h *Host) requestSwitch(args string) {
	if !h.switching.CompareAndSwap(false, true) {
		return
	}
	started := h.spawn(func() {
		defer h.switching.Store(false)
		if err := h.askSwitch(askUser(h.driverCtx), strings.ToLower(strings.TrimSpace(args))); err != nil {
			h.emitError(h.SessionID(), err.Error())
		}
	})
	if !started {
		h.switching.Store(false)
	}
}

func (h *Host) askSwitch(ctx context.Context, name string) error {
	current := h.driver.TypeName()
	if name == "" {
		pick, ok := h.pickType(ctx, current)
		if !ok {
			return nil
		}
		name = pick
	}
	wt, err := LookupType(name)
	if err != nil {
		return err
	}
	if wt.Name == current {
		h.Notify(LevelInfo, fmt.Sprintf(alreadyFmt, wt.Title))
		return nil
	}
	item := conversation.Item{SwitchTo: wt.Name}
	if h.sess.state().Live || h.jobs.Pending() != nil || !h.queue.IsIdle() {
		if !h.HasUI() {
			return ErrSwitchDuringRun
		}
		carry := fmt.Sprintf(confirmCarryFmt, wt.Title)
		answer, ok := h.Select(ctx, fmt.Sprintf(confirmTitleFmt, titleOf(current), wt.Title),
			[]string{carry, confirmSwitchFmt, fmt.Sprintf(suggestStayFmt, titleOf(current))})
		if !ok || (answer != carry && answer != confirmSwitchFmt) {
			return nil
		}
		if request := h.lastRequest.Load(); answer == carry && request != nil {
			item.Text = request.text
		}
		if err := h.Abort(ctx); err != nil {
			return err
		}
	}
	h.enqueue(item)
	return nil
}

// pickType lets the user choose a workflow type from a list that says what
// each is for.
func (h *Host) pickType(ctx context.Context, current string) (string, bool) {
	types := Types()
	if len(types) < 2 {
		h.Notify(LevelInfo, fmt.Sprintf(onlyTypeFmt, titleOf(current)))
		return "", false
	}
	options := make([]string, 0, len(types))
	for _, t := range types {
		options = append(options, TypeLabel(t, current))
	}
	answer, ok := h.Select(ctx, pickTypeTitle, options)
	if !ok {
		return "", false
	}
	if i := slices.Index(options, answer); i >= 0 {
		return types[i].Name, true
	}
	return "", false
}

// TypeLabel is how a workflow type reads in a list to pick from.
func TypeLabel(t adapter.Type, current string) string {
	title := t.Title
	if t.Name == current {
		title += " (current)"
	}
	return fmt.Sprintf(typeOptionFmt, title, t.Description)
}

// canRoute says whether text is worth asking the classifier about: there is
// another type to move to, someone to see the switch, and no run to
// interrupt.
func (h *Host) canRoute(text string) bool {
	return len(Types()) > 1 &&
		h.HasUI() &&
		!strings.HasPrefix(strings.TrimSpace(text), "/") &&
		!h.sess.state().Live
}

// shouldRoute is canRoute for a later prompt, which also needs enough words
// to be a request of its own. A classifier that takes long is not worth
// holding up every prompt for: the user can still switch by hand.
func (h *Host) shouldRoute(text string) bool {
	if !h.canRoute(text) || len(strings.Fields(text)) < routeMinimumWords {
		return false
	}
	slow, ok := h.workflowRouter().(interface{ Slow() bool })
	return !ok || !slow.Slow()
}

// route asks the classifier which type fits text, showing that it is being
// asked. The current type is the answer whenever the classifier fails.
func (h *Host) route(ctx context.Context, text string) (pick, reason string) {
	current := h.driver.TypeName()
	h.SetStatus(routeStatusKey, routeStatusText)
	defer h.SetStatus(routeStatusKey, "")
	pick, reason, err := h.workflowRouter().Route(ctx, text, current, routeChoices())
	if err != nil {
		h.log.Warn("workflow: choose the workflow type", "error", err)
		h.routeFailed.Do(func() {
			h.Notify(LevelWarning, fmt.Sprintf(routeFailedFmt, titleOf(current), err, CmdSwitchWorkflow))
		})
		return current, ""
	}
	h.log.Info("workflow: chose the workflow type", "current", current, "pick", pick, "reason", reason)
	return pick, reason
}

// routeInput checks a later prompt against the other workflow types. A
// switch would drop the conversation so far, so it asks first, and a type the
// user turned down is not offered again in this session.
func (h *Host) routeInput(ctx context.Context, text string, images []llm.Image, deliverAs string) {
	current := h.driver.TypeName()
	pick, reason := h.route(ctx, text)
	if pick != current && !h.declinedTypes[pick] {
		switchTo := fmt.Sprintf(suggestSwitchFmt, titleOf(pick))
		answer, ok := h.Select(risk.With(ctx, risk.Low), fmt.Sprintf(suggestTitleFmt, titleOf(pick), reason, titleOf(current)),
			[]string{switchTo, fmt.Sprintf(suggestStayFmt, titleOf(current))})
		switch {
		case ok && answer == switchTo:
			if err := h.switchWorkflow(ctx, pick, false); err != nil {
				h.emitError(h.SessionID(), err.Error())
			} else {
				h.Notify("success", fmt.Sprintf(switchedFmt, titleOf(pick)))
			}
		default:
			h.declinedTypes[pick] = true
		}
	}
	h.deliverInputWith(ctx, text, images, deliverAs)
}

func (h *Host) workflowRouter() workflowRouter {
	if h.router != nil {
		return h.router
	}
	return classifier.NewScopeChecker(h.models(), h)
}

func routeChoices() []classifier.RouteChoice {
	types := Types()
	choices := make([]classifier.RouteChoice, 0, len(types))
	for _, t := range types {
		choices = append(choices, classifier.RouteChoice{Name: t.Name, Description: t.Description})
	}
	return choices
}

func titleOf(name string) string {
	if t, err := LookupType(name); err == nil && t.Title != "" {
		return t.Title
	}
	return name
}

// carriedText is the conversation the session started with after a workflow
// switch; empty before the first one.
// carriedFor is what a new session hears of the workflow before a switch. A
// stage session starts from its own task and handoffs, which already hold
// what the run needs, so it hears nothing of it.
func (h *Host) carriedFor(staged bool) string {
	if staged {
		return ""
	}
	return h.carriedText()
}

func (h *Host) carriedText() string {
	if carried := h.carried.Load(); carried != nil {
		return *carried
	}
	return ""
}

// newDriver builds a session driver of type wt over this host.
func (h *Host) newDriver(wt adapter.Type) (adapter.Driver, error) {
	return wt.New(adapter.Deps{
		Host:      h,
		Runner:    h.opts.Runner,
		Doer:      h.opts.Doer,
		AgentDir:  h.opts.AgentDir,
		Models:    h.models,
		Secrets:   h.opts.Secrets,
		Guide:     h.guide.Guide,
		Setting:   h.opts.Setting,
		Env:       h.opts.Env,
		Registry:  h.opts.Registry,
		Memory:    h.memoryStore(),
		Vault:     h.vault,
		ToModel:   h.toModel,
		AgentLoop: h.runAgentLoop,
		Metrics:   h.metrics,
		Watch:     h.changes.Watch,
		Previews:  h.opts.Previews,
		GitHub:    h.opts.GitHub,
		Events: func(kind string, data any) {
			h.recordWorkflowEvent(data)
			h.emit(agent.EventType(kind), h.SessionID(), data)
		},
		OnAccount: func(provider, from, to, reason string) {
			h.emit(EventAccountUpdate, h.SessionID(), AccountUpdate{Provider: provider, Account: to, From: from, Reason: reason})
		},
	})
}

// useType makes driver, of type wt, the one the session runs: its routing
// prompt starts new agent sessions and its tools are the ones offered. It
// returns the driver it replaced, nil the first time.
func (h *Host) useType(wt adapter.Type, driver adapter.Driver) adapter.Driver {
	system := wt.Prompt
	if h.opts.SystemPrompt != "" {
		// The operator's own system prompt replaces the type's.
		system = prompt.Content(h.opts.SystemPrompt)
	}
	sets := wt.ToolSets
	if sets == nil {
		sets = adapter.DescribedToolSets
	}
	description := wt.Describe(h.models())
	known, active := sets(description)
	h.tools.setSets(known, active)
	var parallel []string
	for _, tool := range description.Tools {
		if tool.ExecutionMode == adapter.ExecutionParallel {
			parallel = append(parallel, tool.Name)
		}
	}
	return h.driver.Swap(wt, system, driver, parallel)
}
