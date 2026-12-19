package app

import (
	"errors"
	"reflect"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup/steps"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	dialogSetup    = "setup"
	setupDone      = "done:"
	setupTitle     = "Getting started"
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
	// before is the step as it was when it was started. The engine is
	// told beside the loop, so until the step changed it has not begun.
	before *setup.Step
	// left is the question last turned away, which may show a moment longer.
	left string
	// last is the step just left, where the cursor goes.
	last string
}

// toSetup tells the engine something. It does so beside the loop, as the
// engine answers by telling the app what changed.
func (a *App) toSetup(tell func(*setup.Engine) error) Cmd {
	engine := a.opts.Setup
	return func() Msg {
		if err := tell(engine); err != nil {
			return actionErrMsg{op: "setup", err: err}
		}
		return nil
	}
}

func (a *App) setupOf(id string) (setup.Step, bool) {
	for _, step := range a.opts.Setup.Status().Steps {
		if step.ID == id {
			return step, true
		}
	}
	return setup.Step{}, false
}

// openSetup shows the steps.
func (a *App) openSetup() Cmd {
	if a.opts.Setup == nil {
		a.notice("info", setupNothing)
		return nil
	}
	a.setup = setupState{listed: true, offered: true}
	return a.drawSetup()
}

// drawSetup brings the dialogs in line with the daemon's setup.
func (a *App) drawSetup() Cmd {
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
		a.waitSetup(step)
		a.setup.question = ""
		return nil
	}
	// The step is over: here, or taken in another frontend.
	a.closeSetup()
	a.setup.step, a.setup.question = "", ""
	if !ok {
		return nil
	}
	if step.State == setup.Done {
		a.notice("success", strings.TrimSuffix(step.Title+": "+step.Detail, ": "))
		if a.modelStatus().Primary == "" {
			return Batch(a.loadModels(), a.drawSetup())
		}
	} else if step.Detail != "" {
		a.notice("error", step.Title+": "+step.Detail)
	}
	return a.drawSetup()
}

func (a *App) setupOnScreen() bool {
	top := a.overlay.Top()
	return top != nil && (top.ID() == dialogSetup || top.ID() == dialogAsk && a.setup.question != "")
}

// closeSetup takes the setup's dialog off the screen.
func (a *App) closeSetup() {
	if !a.setupOnScreen() {
		return
	}
	a.askSpec, a.pick = askHooks{}, pickState{}
	a.removeDialog(a.overlay.Top().ID())
}

func (a *App) listSetup(status setup.Status) {
	items := make([]DialogItem, 0, len(status.Steps)+1)
	next, needed := -1, false
	connecting := false
	for _, step := range status.Steps {
		if step.ID == steps.Models {
			connecting = step.State != setup.Done
		}
		if connecting && step.ID == steps.Primary && step.State != setup.Done {
			continue
		}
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
	done := DialogItem{ID: setupDone, Label: "Start using endmin", Doc: "/setup brings this back any time."}
	if !status.Ready {
		done.Label, done.Doc = "Not now", "endmin cannot answer until it has an AI model. /setup brings this back any time."
	}
	items = append(items, done)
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
	a.chooseDialog(dialogSetup, setupTitle, items, false, true, func(item DialogItem) Cmd {
		if item.ID == setupDone {
			return a.leaveSetup()
		}
		a.setup.step, a.setup.question, a.setup.before = item.ID, "", nil
		if step, ok := a.setupOf(item.ID); ok {
			a.setup.before = &step
		}
		return a.toSetup(func(e *setup.Engine) error { return e.Start(item.ID) })
	})
	if sel, ok := a.overlay.Top().(*Selector); ok {
		sel.SetSubtitle(setupIntro(status))
		sel.SetCursorID(cursor)
	}
	a.setup.kept = true
}

func setupIntro(status setup.Status) string {
	if status.Ready {
		return "You're ready to chat. The remaining steps are optional."
	}
	return "Connect an AI model to start chatting. Everything else can wait."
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
func (a *App) leaveSetup() Cmd {
	a.closeSetup()
	a.setup = setupState{offered: true}
	return a.toSetup(func(e *setup.Engine) error { return e.Seen() })
}

// quitStep puts the step being taken off, or says no when something waits
// for it.
func (a *App) quitStep() Cmd {
	id := a.setup.step
	step, ok := a.setupOf(id)
	leave := a.toSetup(func(e *setup.Engine) error { return e.Leave(id, ok && step.Wanted != "") })
	a.setup.last, a.setup.left = id, a.setup.question
	a.closeSetup()
	a.setup.step, a.setup.question, a.setup.before = "", "", nil
	a.setup.offered = true
	return Batch(leave, a.drawSetup())
}

// setupClosed is esc on a setup list.
func (a *App) setupClosed() Cmd {
	if a.setup.step != "" {
		return a.quitStep()
	}
	return a.leaveSetup()
}

// waitSetup shows that a step goes on by itself.
func (a *App) waitSetup(step setup.Step) {
	doing := step.Detail
	if doing == "" {
		doing = "One moment"
	}
	a.closeSetup()
	a.chooseDialog(dialogSetup, step.Title, nil, false, true, nil)
	if sel, ok := a.overlay.Top().(*Selector); ok {
		sel.SetEmpty(doing + "…")
	}
}

// askSetup draws a question by its kind.
func (a *App) askSetup(step setup.Step) Cmd {
	q := *step.Question
	a.closeSetup()
	a.setup.question = q.ID
	answer := func(value string) Cmd {
		return a.toSetup(func(e *setup.Engine) error { return e.Answer(step.ID, q.ID, value) })
	}
	note := q.Note
	if step.Wanted != "" {
		note = strings.TrimSpace(upperFirst(step.Wanted) + ". " + note)
	}
	if q.Kind == setup.Choice {
		items := make([]DialogItem, len(q.Options))
		for i, option := range q.Options {
			items[i] = DialogItem{ID: option.ID, Label: option.Label, Detail: option.Note, Doc: option.Doc, Group: option.Group}
		}
		a.chooseDialog(dialogSetup, q.Prompt, items, len(items) > 10, true, func(item DialogItem) Cmd { return answer(item.ID) })
		if sel, ok := a.overlay.Top().(*Selector); ok {
			sel.SetSubtitle(strings.TrimSpace(q.Error + " " + note))
		}
		return nil
	}
	doc := note
	if q.Code != "" {
		doc = strings.TrimSpace(doc + "\n\nCode: " + q.Code)
	}
	state := askState{
		prompt: q.Prompt, doc: doc, link: q.URL, code: q.Code,
		secret:   q.Kind == setup.Secret || q.PasteSecret,
		onSubmit: answer,
		onCancel: a.quitStep,
	}
	switch {
	case q.Kind == setup.Link && q.Paste == "":
		state.hint = setupOwnAccord
	case q.Kind == setup.Link:
		state.hint = "Paste " + q.Paste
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
	if ask, ok := a.overlay.Top().(*Ask); ok {
		ask.err = q.Error
		// A page the answer may come from opens when it is asked for.
		ask.Opens = q.Kind == setup.Link && q.Error == ""
	}
	return nil
}

func upperFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// needsSetup says whether nothing can answer yet.
func (a *App) needsSetup() bool {
	if a.opts.Setup == nil || a.modelStatus().Primary != "" || len(a.models) > 0 {
		return false
	}
	status := a.opts.Setup.Status()
	return len(status.Steps) > 0 && !status.Ready
}

// modelStep is the step that would give a run a model, while one is left.
func (a *App) modelStep() string {
	if a.opts.Setup == nil {
		return ""
	}
	for _, step := range a.opts.Setup.Status().Steps {
		if (step.ID == steps.Models || step.ID == steps.Primary) && step.State != setup.Done {
			return step.ID
		}
	}
	return ""
}

func noModel(err error) bool {
	var none *core.ErrPrimaryModel
	return errors.As(err, &none) || errors.Is(err, core.ErrNoPrimaryModel)
}

// modelReadyMsg says that the step a task waited on is over, well or not.
type modelReadyMsg struct {
	task core.Task
	err  error
}

// awaitModel has the user take the step, and then starts task.
func (a *App) awaitModel(step string, task core.Task) Cmd {
	engine, ctx := a.opts.Setup, a.ctx
	return func() Msg {
		return modelReadyMsg{task: task, err: engine.Need(ctx, step, "to answer your message")}
	}
}

func (a *App) modelReady(msg modelReadyMsg) Cmd {
	if msg.err != nil || a.run != nil || a.startPend {
		if msg.err != nil {
			a.effect(view.Draft, "before", msg.task.Text)
			a.notice("info", "Not sent: endmin has no AI model yet. What you wrote is back in the box, and /setup connects a model when you are ready.")
		}
		return nil
	}
	// What the user wrote shows already, from when it did not start.
	msg.task.Model, msg.task.Pin = a.draft.model, a.draft.pin
	a.startPend = true
	return a.startTask(msg.task)
}
