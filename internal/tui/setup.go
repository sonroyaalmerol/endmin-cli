package tui

import (
	"context"
	"errors"
	"reflect"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
)

// Setup is what the backend sets up with the user. The terminal draws its
// Status and hands on answers; what any of it is about is the backend's.
type Setup interface {
	Status() setup.Status
	// Changes wakes when Status changed.
	Changes() <-chan struct{}
	Start(step string)
	Answer(step, question, value string)
	Leave(step string)
	Skip(step string)
	Seen()
	// Opened tells that the question's page is open in this machine's browser.
	Opened(ctx context.Context, step string, q setup.Question)
}

const (
	dialogSetup    = "setup"
	setupDone      = "done:"
	setupTitle     = "Getting started"
	setupHint      = "↑↓ move • enter take a step • esc done"
	setupStepHint  = "enter pick • esc later"
	setupWaitHint  = "esc later"
	setupNothing   = "This opens once endmin runs in its daemon."
	setupOwnAccord = "Nothing to type here: this goes on once you are done on the page."
)

// setupState is what of the setup is on screen.
type setupState struct {
	// listed is set while the steps show, or come back after a question.
	listed bool
	// step is being taken, and question is the one drawn for it.
	step, question string
	// offered is set once the steps opened by themselves.
	offered bool
	// kept says the cursor stays where the user left it.
	kept bool
	// before is the step as it was when it was started. What the frontend
	// knows trails the daemon, so until the step changed it has not begun.
	before *setup.Step
	// left is the question last turned away, which may show a moment longer.
	left string
	// last is the step just left, where the cursor goes.
	last string
}

func (a *ui) setupOf(id string) (setup.Step, bool) {
	for _, step := range a.opts.Setup.Status().Steps {
		if step.ID == id {
			return step, true
		}
	}
	return setup.Step{}, false
}

type setupMovedMsg struct{}

func (a *ui) awaitSetup() tea.Cmd {
	if a.opts.Setup == nil {
		return nil
	}
	changes, ctx := a.opts.Setup.Changes(), a.parent
	return func() tea.Msg {
		select {
		case <-changes:
			return setupMovedMsg{}
		case <-ctx.Done():
			return nil
		}
	}
}

// openSetup shows the steps.
func (a *ui) openSetup() tea.Cmd {
	if a.opts.Setup == nil {
		a.notice("info", setupNothing)
		return a.commitCmd()
	}
	a.setup = setupState{listed: true, offered: true}
	return a.drawSetup()
}

// drawSetup brings the dialogs in line with the daemon's setup.
func (a *ui) drawSetup() tea.Cmd {
	if a.opts.Setup == nil || a.promptPending() {
		return nil
	}
	status := a.opts.Setup.Status()
	busy := a.overlay.Len() > 0 && !a.setupOnScreen()
	if a.setup.step == "" {
		for _, step := range status.Steps {
			// Something waits for this step right now.
			if step.Wanted != "" && step.Question != nil && step.Question.ID != a.setup.left && !busy {
				a.setup.step = step.ID
			}
		}
	}
	if a.setup.step == "" {
		if status.Open && !a.setup.offered && !busy && a.run == nil && !a.startPend {
			a.setup.listed, a.setup.offered = true, true
		}
		if a.setup.listed && !busy {
			a.listSetup(status)
		}
		return nil
	}
	step, ok := a.setupOf(a.setup.step)
	if ok && a.setup.before != nil {
		if reflect.DeepEqual(step, *a.setup.before) {
			return nil
		}
		a.setup.before = nil
	}
	switch {
	case ok && step.Question != nil:
		if a.setup.question == step.Question.ID {
			return nil
		}
		return a.askSetup(step)
	case ok && step.State == setup.Working:
		a.setup.question = ""
		a.waitSetup(step)
		return nil
	}
	// The step is over: here, or taken in another frontend.
	a.setup.step, a.setup.question = "", ""
	a.closeSetup()
	if !ok {
		return nil
	}
	if step.State == setup.Done {
		a.notice("success", strings.TrimSuffix(step.Title+": "+step.Detail, ": "))
		if a.primary == "" {
			return tea.Batch(a.commitCmd(), a.loadModels(), a.drawSetup())
		}
	} else if step.Detail != "" {
		a.notice("error", step.Title+": "+step.Detail)
	}
	return tea.Batch(a.commitCmd(), a.drawSetup())
}

func (a *ui) setupOnScreen() bool {
	top := a.overlay.Top()
	return top != nil && (top.ID() == dialogSetup || top.ID() == dialogAsk && a.setup.question != "")
}

// closeSetup takes the setup's dialog off the screen, giving the user back
// what they were typing.
func (a *ui) closeSetup() {
	if top := a.overlay.Top(); top != nil && top.ID() == dialogAsk && a.setupAsks {
		draft := a.askSpec.draft
		a.askSpec = askHooks{}
		a.restoreAfterAsk(draft)
		a.removeDialog(dialogAsk)
	}
	a.setupAsks = false
	if a.overlay.Contains(dialogSetup) {
		a.pick = pickState{}
		a.removeDialog(dialogSetup)
	}
}

func (a *ui) listSetup(status setup.Status) {
	items := make([]DialogItem, 0, len(status.Steps)+1)
	next, needed := -1, false
	for _, step := range status.Steps {
		mark, title := "○", step.Title
		must := step.Required && step.State != setup.Done
		switch step.State {
		case setup.Done:
			mark = "✓"
		case setup.Skipped:
			mark = "–"
		case setup.Asking, setup.Working:
			mark = "…"
		}
		if must {
			title += " (needed)"
		}
		// The cursor starts at what is needed, or else at the first left.
		if step.State == setup.Todo && (next < 0 || must && !needed) {
			next, needed = len(items), must
		}
		items = append(items, DialogItem{ID: step.ID, Label: mark + " " + title, Detail: step.Detail, Doc: step.Why})
	}
	items = append(items, DialogItem{ID: setupDone, Label: "Start using endmin", Doc: "/setup brings this back any time."})
	if next < 0 {
		next = len(items) - 1
	}
	cursor := items[next].ID
	if at := a.setup.last; at != "" {
		if step, ok := a.setupOf(at); ok && step.State != setup.Done {
			cursor = at
		}
		a.setup.last = ""
	}
	if old, ok := a.overlay.Top().(*Selector); ok && old.ID() == dialogSetup {
		if sameItems(old.items, items) {
			return
		}
		if item, ok := old.Selected(); ok && a.setup.kept {
			cursor = item.ID
		}
	}
	a.closeSetup()
	a.chooseDialog(dialogSetup, setupTitle, items, false, true, func(item DialogItem) tea.Cmd {
		if item.ID == setupDone {
			return a.leaveSetup()
		}
		a.setup.step, a.setup.question, a.setup.before = item.ID, "", nil
		if step, ok := a.setupOf(item.ID); ok {
			a.setup.before = &step
		}
		a.opts.Setup.Start(item.ID)
		return nil
	})
	if sel, ok := a.overlay.Top().(*Selector); ok {
		sel.SetHint(setupHint)
		sel.SetSubtitle("endmin looked around and set up what it could. The rest takes a few clicks.")
		sel.SetCursorID(cursor)
	}
	a.setup.kept = true
}

func sameItems(a, b []DialogItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Label != b[i].Label || a[i].Detail != b[i].Detail {
			return false
		}
	}
	return true
}

// leaveSetup closes the steps: the user has been through them.
func (a *ui) leaveSetup() tea.Cmd {
	a.closeSetup()
	a.setup = setupState{offered: true}
	a.opts.Setup.Seen()
	return nil
}

// quitStep puts the step being taken off, or says no when something waits
// for it.
func (a *ui) quitStep() tea.Cmd {
	id := a.setup.step
	if step, ok := a.setupOf(id); ok && step.Wanted != "" {
		a.opts.Setup.Skip(id)
	} else {
		a.opts.Setup.Leave(id)
	}
	a.setup.last, a.setup.left = id, a.setup.question
	a.setup.step, a.setup.question, a.setup.before = "", "", nil
	a.setup.offered = true
	a.closeSetup()
	return a.drawSetup()
}

// setupClosed is esc on a setup list.
func (a *ui) setupClosed() tea.Cmd {
	if a.setup.step != "" {
		return a.quitStep()
	}
	return a.leaveSetup()
}

// waitSetup shows that a step goes on by itself.
func (a *ui) waitSetup(step setup.Step) {
	doing := step.Detail
	if doing == "" {
		doing = "One moment"
	}
	if old, ok := a.overlay.Top().(*Selector); ok && old.ID() == dialogSetup && old.Title() == step.Title && len(old.items) == 0 {
		old.SetEmpty(doing + "…")
		return
	}
	a.closeSetup()
	a.chooseDialog(dialogSetup, step.Title, nil, false, true, nil)
	if sel, ok := a.overlay.Top().(*Selector); ok {
		sel.SetEmpty(doing + "…")
		sel.SetHint(setupWaitHint)
	}
}

// askSetup draws a question by its kind.
func (a *ui) askSetup(step setup.Step) tea.Cmd {
	q := *step.Question
	a.closeSetup()
	a.setup.question = q.ID
	answer := func(value string) tea.Cmd {
		a.opts.Setup.Answer(step.ID, q.ID, value)
		return nil
	}
	note := q.Note
	if step.Wanted != "" {
		note = strings.TrimSpace(upperFirst(step.Wanted) + ". " + note)
	}
	if q.Kind == setup.Choice {
		items := make([]DialogItem, len(q.Options))
		for i, option := range q.Options {
			items[i] = DialogItem{ID: option.ID, Label: option.Label, Detail: option.Note}
		}
		a.chooseDialog(dialogSetup, q.Prompt, items, len(items) > 10, true, func(item DialogItem) tea.Cmd { return answer(item.ID) })
		if sel, ok := a.overlay.Top().(*Selector); ok {
			sel.SetHint(setupStepHint)
			sel.SetSubtitle(strings.TrimSpace(q.Error + " " + note))
		}
		return nil
	}
	doc := note
	if q.Code != "" {
		doc = strings.TrimSpace(doc + "\n\nCode: " + q.Code)
	}
	todo := doc
	if q.Error != "" {
		doc = q.Error + "\n\n" + doc
	}
	state := askState{
		prompt: q.Prompt, doc: doc, link: q.URL, todo: todo,
		secret:   q.Kind == setup.Secret || q.PasteSecret,
		onSubmit: answer,
		onCancel: a.quitStep,
	}
	if q.URL != "" {
		state.hint = signInHint
	}
	if q.Kind == setup.Link {
		state.validate = func(value string) error {
			switch {
			case q.Paste == "":
				return errors.New(setupOwnAccord)
			case strings.TrimSpace(value) == "":
				return errors.New("Paste " + q.Paste + " here.")
			}
			return nil
		}
	}
	a.openAsk(state, q.Default)
	a.setupAsks = true
	if q.Kind != setup.Link || q.Error != "" {
		return nil
	}
	ctx := a.ctx
	return tea.Batch(a.openLink(q.URL), func() tea.Msg {
		a.opts.Setup.Opened(ctx, step.ID, q)
		return nil
	})
}

func upperFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// needsSetup says whether nothing can answer yet.
func (a *ui) needsSetup() bool {
	if a.opts.Setup == nil || a.primary != "" || len(a.models) > 0 {
		return false
	}
	status := a.opts.Setup.Status()
	return len(status.Steps) > 0 && !status.Ready
}
