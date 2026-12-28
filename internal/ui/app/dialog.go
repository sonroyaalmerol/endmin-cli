package app

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup/steps"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	dialogModel    = "model"
	dialogEffort   = "effort"
	dialogSettings = "settings"
	dialogResume   = "resume"
	dialogChoose   = "choose"
	dialogAsk      = "ask"
	dialogUI       = "ui"
	permissionID   = "permission:"
)

type pickState struct {
	onPick func(overlay.DialogItem) Cmd
	// onClose runs when the list is closed without a pick, to go back.
	onClose func() Cmd
	keep    bool
	keys    []pickKey
}

// pickKey is something else to do with an option.
type pickKey struct {
	key, label string
	do         func() Cmd
}

type askState struct {
	prompt   string
	secret   bool
	doc      string
	hint     string
	link     string // a web page the answer comes from
	code     string // to be typed there
	onSubmit func(string) Cmd
	onCancel func() Cmd
	validate func(string) error
}

type promptRequest struct {
	permission *permissionPromptData
	ui         *uiRequestData
}

type askHooks struct {
	validate func(string) error
	onSubmit func(string) Cmd
	onCancel func() Cmd
}

type configResultMsg struct {
	level string
	text  string
	next  func() Cmd
}

func (a *App) topSelector() *overlay.Selector {
	sel, _ := a.overlay.Top().(*overlay.Selector)
	return sel
}

func (a *App) selectorByID(id string) *overlay.Selector {
	sel, _ := a.overlay.Get(id).(*overlay.Selector)
	return sel
}

func (a *App) promptPending() bool {
	if a.uiActive != nil {
		return true
	}
	for i := 0; i < a.overlay.Len(); i++ {
		id := a.overlay.At(i).ID()
		if strings.HasPrefix(id, permissionID) || strings.HasPrefix(id, dialogUI+":") {
			return true
		}
	}
	return false
}

func (a *App) choose(title string, items []overlay.DialogItem, filter bool, onPick func(overlay.DialogItem) Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, false, onPick)
}

func (a *App) chooseKeepID(id, title string, items []overlay.DialogItem, filter bool, onPick func(overlay.DialogItem) Cmd) {
	a.chooseDialog(id, title, items, filter, true, onPick)
}

func (a *App) chooseDialog(id, title string, items []overlay.DialogItem, filter, keep bool, onPick func(overlay.DialogItem) Cmd) {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.overlay.Clear()
	a.pick = pickState{onPick: onPick, keep: keep}
	a.overlay.Push(overlay.NewSelector(id, title, items, filter))
}

func (a *App) ask(prompt string, secret bool, initial string, onSubmit func(string) Cmd) {
	a.openAsk(askState{prompt: prompt, secret: secret, onSubmit: onSubmit}, initial)
}

func (a *App) openAsk(state askState, initial string) Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return nil
	}
	a.overlay.Clear()
	a.pick = pickState{}
	a.askSpec = askHooks{validate: state.validate, onSubmit: state.onSubmit, onCancel: state.onCancel}
	ask := overlay.NewAsk(dialogAsk, state.prompt)
	ask.Doc = state.doc
	ask.Hint = state.hint
	ask.Secret = state.secret
	ask.Link = state.link
	ask.Code = state.code
	ask.Initial = initial
	a.overlay.Push(ask)
	return nil
}

func (a *App) cancelAsk(id string) Cmd {
	hooks := a.askSpec
	a.askSpec = askHooks{}
	a.removeDialog(id)
	if hooks.onCancel != nil {
		return hooks.onCancel()
	}
	return nil
}

func (a *App) submitAsk(id, value string) Cmd {
	hooks := a.askSpec
	a.askSpec = askHooks{}
	a.removeDialog(id)
	if hooks.onSubmit != nil {
		return hooks.onSubmit(value)
	}
	return nil
}

func (a *App) closedDialog(closed overlay.Dialog) Cmd {
	id := closed.ID()
	switch {
	case id == dialogSetup:
		return a.setupClosed()
	case strings.HasPrefix(id, permissionID):
		return a.rejectPermission(id)
	case id == dialogAsk:
		return a.cancelAsk(id)
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		a.releaseUI()
		a.removeDialog(id)
		if !ok {
			return nil
		}
		return a.respondUI(request, "", false)
	case id == dialogResume:
		a.pick = pickState{}
		a.removeDialog(id)
		if prompt := a.takePickPrompt(); prompt != "" {
			return a.submit(prompt, false, core.Attached{})
		}
		return nil
	default:
		back := a.pick.onClose
		a.pick = pickState{}
		a.removeDialog(id)
		if back != nil {
			return back()
		}
		return nil
	}
}

func (a *App) selectedDialog(closed *overlay.Selector, value string) Cmd {
	id := closed.ID()
	switch {
	case strings.HasPrefix(id, permissionID):
		prompt, ok := a.currentPermission()
		if !ok || permissionID+prompt.RequestID != id {
			ok = false
		} else {
			a.permPrompt = nil
		}
		a.removeDialog(id)
		if !ok {
			return nil
		}
		return a.respondPermission(prompt.RequestID, value)
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		a.releaseUI()
		a.removeDialog(id)
		if !ok {
			return nil
		}
		if value == otherAnswerID {
			// The same request, now answered in the editor.
			request.Kind = "editor"
			request.Content = ""
			a.showUIRequest(request)
			return nil
		}
		return a.respondUI(request, value, true)
	case id == dialogModel:
		a.removeDialog(id)
		if value == savedModelsID {
			return a.scopedModelsCommand("", func() Cmd { a.openModelSelector(); return nil })
		}
		if value == autoModelID {
			return a.applyAutoModel()
		}
		return a.applyModel(value)
	case id == dialogEffort:
		a.removeDialog(id)
		return a.applyEffort(value)
	case id == dialogResume:
		a.removeDialog(id)
		a.pick = pickState{}
		item, ok := closed.Selected()
		if !ok {
			return nil
		}
		if runID, ok := strings.CutPrefix(item.ID, storedRunPrefix); ok {
			cmd := a.restoreRunID(runID)
			if prompt := a.takePickPrompt(); prompt != "" {
				return Batch(cmd, a.submit(prompt, false, core.Attached{}))
			}
			return cmd
		}
		if runID, ok := strings.CutPrefix(item.ID, liveRunPrefix); ok {
			cmd := a.attachRun(runID)
			if prompt := a.takePickPrompt(); prompt != "" {
				return Batch(cmd, a.submit(prompt, false, core.Attached{}))
			}
			return cmd
		}
		if strings.HasSuffix(item.Label, inUseSuffix) {
			a.notice("error", "session is open in another endmin")
			return nil
		}
		cmd := a.resumeFrom(item.ID)
		if prompt := a.takePickPrompt(); prompt != "" {
			return Batch(cmd, a.submit(prompt, false, core.Attached{}))
		}
		return cmd
	}
	item, _ := closed.Selected()
	onPick := a.pick.onPick
	keep := a.pick.keep
	if onPick == nil {
		return nil
	}
	if !keep {
		a.pick = pickState{}
		a.removeDialog(id)
	}
	return onPick(item)
}

func (a *App) answeredDialog(id, value string) Cmd {
	if id == dialogAsk {
		return a.submitAsk(id, value)
	}
	request, ok := a.currentUI(id)
	if ok && strings.TrimSpace(value) == awaySlash {
		// Still open: the session takes it back itself.
		return a.goAway()
	}
	a.releaseUI()
	a.removeDialog(id)
	if !ok {
		return nil
	}
	return a.respondUI(request, value, true)
}

func (a *App) removeDialog(id string) {
	a.overlay.Remove(id)
	a.dialogRemoved()
}

func (a *App) dialogRemoved() {
	a.showNextPrompt()
}

func (a *App) showNextPrompt() {
	if a.overlay.Len() > 0 || a.uiActive != nil || len(a.prompts) == 0 {
		return
	}
	index := -1
	for i, request := range a.prompts {
		if request.permission != nil {
			index = i
			break
		}
	}
	if index < 0 {
		index = 0
	}
	next := a.prompts[index]
	a.prompts = append(a.prompts[:index], a.prompts[index+1:]...)
	if next.permission != nil {
		a.showPermission(*next.permission)
		return
	}
	if next.ui != nil {
		a.showUIRequest(*next.ui)
	}
}

func (a *App) saveSelectorDefault() Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	kind := sel.ID()
	if item.ID == savedModelsID {
		return nil
	}
	a.removeDialog(kind)
	if kind == dialogModel {
		return a.saveDefaultModel(item.ID)
	}
	key := "default.effort"
	apply := a.applyEffort(item.ID)
	svc := a.opts.Config
	if svc == nil {
		return Batch(apply, a.configUnavailable())
	}
	if err := svc.Set(key, item.ID); err != nil {
		a.notice("error", "settings: "+err.Error())
		return Batch(apply)
	}
	a.notice("success", "saved as default")
	return Batch(apply)
}

// saveDefaultModel makes the selected model the head of the pool leading
// what is in front, home's or the workflow's, and keeps the rest of that pool
// as fallbacks.
func (a *App) saveDefaultModel(id string) Cmd {
	if id == autoModelID {
		return a.applyAutoModel()
	}
	apply := a.applyModel(id)
	svc := a.opts.Config
	if svc == nil {
		return Batch(apply, a.configUnavailable())
	}
	role, leader := spec.Home, spec.Home.Spec().Label
	if status := a.modelStatus(); status.Role != "" {
		if r, ok := spec.ParseRole(status.Role); ok {
			role, leader = r, cmp.Or(status.Leader, r.Spec().Label)
		}
	}
	next := promoteModel(a.leadChain(role), id)
	if err := svc.SetChain(role.String(), next); err != nil {
		a.notice("error", "models: "+err.Error())
		return Batch(apply)
	}
	a.notice("success", "saved as the "+leader+" model")
	return Batch(apply)
}

// promoteModel moves id to the head of list, keeping every other entry as a
// trailing fallback and dropping duplicates.
func promoteModel(list []string, id string) []string {
	next := make([]string, 0, len(list)+1)
	next = append(next, id)
	for _, entry := range list {
		if entry == id {
			continue
		}
		next = append(next, entry)
	}
	return next
}

func (a *App) openModelSelector() {
	sel := overlay.NewSelector(dialogModel, modelSelectorTitle, a.modelSelectorItems(), true)
	a.overlay.Push(sel)
	sel.SetSubtitle(a.modelSelectorSubtitle())
	sel.SetEmpty(a.modelSelectorEmpty())
	status := a.modelStatus()
	if id := cmp.Or(status.Pinned, status.Current); id != "" {
		sel.SetCursorID(id)
	}
}

// effortChoices are the current model's effort levels when its provider
// lists them, the usual ones otherwise, plus the active level if neither has
// it.
func (a *App) effortChoices() []string {
	status := a.modelStatus()
	choices := append([]string(nil), effortLevels...)
	base, _ := modelrow.ListedEffort(a.efforts, spec.NormalizeModelKey(status.Current))
	if listed := a.efforts[base]; len(listed) > 0 {
		choices = slices.Clone(listed)
	}
	if status.Effort == "" || slices.Contains(choices, status.Effort) {
		return choices
	}
	return append(choices, status.Effort)
}

func (a *App) openEffortSelector() {
	items := overlay.DialogItemsFromStrings(a.effortChoices())
	sel := overlay.NewSelector(dialogEffort, "Thinking", items, false)
	a.overlay.Push(sel)
	sel.SetCursorID(a.modelStatus().Effort)
}

func (a *App) applyEffort(level string) Cmd {
	if a.run == nil {
		a.draft.effort = level
		return nil
	}
	return a.onRun("effort", func(ctx context.Context, run Runner) error { return run.SetEffort(ctx, level) })
}

func (a *App) cycleEffort() Cmd {
	choices := a.effortChoices()
	index := slices.Index(choices, a.modelStatus().Effort)
	next := choices[(index+1)%len(choices)]
	return a.applyEffort(next)
}

func (a *App) currentPermission() (permissionPromptData, bool) {
	if a.permPrompt == nil {
		return permissionPromptData{}, false
	}
	return *a.permPrompt, true
}

func (a *App) queuePermission(prompt permissionPromptData) {
	value := prompt
	a.prompts = append(a.prompts, promptRequest{permission: &value})
	a.showNextPrompt()
}

func (a *App) showPermission(prompt permissionPromptData) {
	items := make([]overlay.DialogItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, overlay.DialogItem{ID: option.OptionID, Label: option.Name, Detail: option.Kind})
	}
	a.permPrompt = &prompt
	sel := overlay.NewSelector(permissionID+prompt.RequestID, toolview.ToolTitle(prompt.ToolCall), items, false)
	a.overlay.Push(sel)
}

func (a *App) rejectPermission(id string) Cmd {
	prompt, ok := a.currentPermission()
	if !ok || permissionID+prompt.RequestID != id {
		a.removeDialog(id)
		return nil
	}
	a.permPrompt = nil
	a.removeDialog(id)
	option, rejected := rejectOption(prompt)
	if !rejected {
		return nil
	}
	return a.respondPermission(prompt.RequestID, option.OptionID)
}

func (a *App) resolvePermission(requestID string) {
	kept := a.prompts[:0]
	for _, request := range a.prompts {
		if request.permission == nil || request.permission.RequestID != requestID {
			kept = append(kept, request)
		}
	}
	a.prompts = kept
	if a.permPrompt != nil && a.permPrompt.RequestID == requestID {
		a.permPrompt = nil
	}
	a.removeDialog(permissionID + requestID)
}

func (a *App) respondPermission(requestID, optionID string) Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	return func() Msg {
		if err := run.RespondPermission(requestID, optionID); err != nil {
			return actionErrMsg{op: "permission", err: err}
		}
		return nil
	}
}

func rejectOption(prompt permissionPromptData) (permissionOptionData, bool) {
	for _, option := range prompt.Options {
		if option.Kind == "reject_once" {
			return option, true
		}
	}
	for _, option := range prompt.Options {
		if option.Kind == "reject_always" {
			return option, true
		}
	}
	return permissionOptionData{}, false
}

func (a *App) queueUI(request uiRequestData) {
	value := request
	a.prompts = append(a.prompts, promptRequest{ui: &value})
	a.showNextPrompt()
}

// dropUI takes a question off the screen that was answered elsewhere.
func (a *App) dropUI(requestID string) {
	a.prompts = slices.DeleteFunc(a.prompts, func(p promptRequest) bool { return p.ui != nil && p.ui.RequestID == requestID })
	id := dialogUI + ":" + requestID
	if _, ok := a.currentUI(id); ok {
		a.releaseUI()
		a.removeDialog(id)
	}
}

// goAway has the model answer the question on screen, and those to come.
func (a *App) goAway() Cmd {
	run, ctx := a.run, a.ctx
	if run == nil {
		return nil
	}
	return func() Msg {
		if err := run.FollowUp(ctx, awaySlash+" on"); err != nil {
			return actionErrMsg{op: "afk", err: err}
		}
		return nil
	}
}

// fromAgent says whether a dialog is a question or a permission prompt of the
// session rather than one of the program's own.
func fromAgent(id string) bool {
	return strings.HasPrefix(id, dialogUI+":") || strings.HasPrefix(id, permissionID)
}

func (a *App) showUIRequest(request uiRequestData) {
	id := dialogUI + ":" + request.RequestID
	a.uiActive = &request
	switch request.Kind {
	case "secret":
		// It goes straight to the host, so it never reaches the transcript.
		ask := overlay.NewAsk(id, request.Title)
		ask.Doc = secretDoc
		ask.Secret = true
		a.overlay.Push(ask)
	case "editor":
		ask := overlay.NewAsk(id, request.Title)
		ask.Initial = request.Content
		ask.Long = true
		a.overlay.Push(ask)
	default:
		a.overlay.Push(newQuestion(id, request))
	}
}

// newQuestion shows a select request the way a question reads: the question
// above numbered answers, and a last entry to type an answer when the asker
// accepts one.
func newQuestion(id string, request uiRequestData) *overlay.Selector {
	items := overlay.DialogItemsFromStrings(request.Options)
	if request.Other {
		items = append(items, overlay.DialogItem{ID: otherAnswerID, Label: otherAnswerLabel})
	}
	s := overlay.NewSelector(id, questionTitle, items, false)
	s.SetBody(request.Title)
	s.SetNumbered(true)
	if request.Cursor != "" {
		s.SetCursorID(request.Cursor)
	}
	return s
}

func (a *App) currentUI(id string) (uiRequestData, bool) {
	if a.uiActive == nil || id != dialogUI+":"+a.uiActive.RequestID {
		return uiRequestData{}, false
	}
	return *a.uiActive, true
}

func (a *App) releaseUI() { a.uiActive = nil }

func (a *App) respondUI(request uiRequestData, value string, ok bool) Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	return func() Msg {
		if err := run.RespondUI(request.RequestID, value, ok); err != nil {
			return actionErrMsg{op: "ui", err: err}
		}
		return nil
	}
}

const (
	// otherAnswerID is the option that lets the user type an answer instead.
	otherAnswerID    = "\x00other"
	otherAnswerLabel = "Type your own answer…"
	questionTitle    = "Question"
	secretDoc        = "The agent never sees this value: it gets a placeholder, and the value is kept in memory only for this session."
)

func (a *App) dialogEvent(ev view.Event) (Cmd, bool) {
	name, do, found := strings.Cut(ev.Do, "/")
	if !found || !strings.HasPrefix(name, "dialog-") {
		return nil, false
	}
	switch top := a.overlay.Top().(type) {
	case *overlay.Selector:
		if top.Name() != name {
			return nil, true
		}
		top.SetQuery(ev.Query)
		if do != overlay.DoClose {
			top.SetCursorID(ev.Value)
		}
		switch {
		case do == overlay.DoClose:
			return a.closedDialog(top), true
		case do == overlay.DoPick:
			if _, ok := top.Selected(); !ok {
				return nil, true
			}
			return a.selectedDialog(top, top.CursorID()), true
		case do == overlay.DoKey+overlay.DoSave:
			return a.saveSelectorDefault(), true
		case do == overlay.DoKey+overlay.DoAccount:
			return a.modelAccountAction(), true
		case do == overlay.DoKey+"away":
			return a.goAway(), true
		case do == overlay.DoKey+"scope":
			a.toggleResumeScope()
			return nil, true
		}
		for _, key := range a.pick.keys {
			if do == overlay.DoKey+key.key {
				return key.do(), true
			}
		}
	case *overlay.Ask:
		if top.Name() != name {
			return nil, true
		}
		if do == overlay.DoClose {
			return a.closedDialog(top), true
		}
		if validate := a.askSpec.validate; validate != nil && top.ID() == dialogAsk {
			if err := validate(ev.Value); err != nil {
				top.SetErr(err.Error())
				return nil, true
			}
		}
		return a.answeredDialog(top.ID(), ev.Value), true
	}
	return nil, true
}

func (a *App) dialogActions(s *overlay.Selector) []view.Action {
	var out []view.Action
	add := func(do, key, label string) {
		out = append(out, view.Action{Do: s.Name() + "/" + do, Key: key, Label: label})
	}
	closes := true
	if strings.HasPrefix(s.ID(), permissionID) {
		if prompt, ok := a.currentPermission(); ok {
			_, closes = rejectOption(prompt)
		}
	}
	for _, key := range a.pick.keys {
		add(overlay.DoKey+key.key, key.key, key.label)
	}
	switch {
	case s.ID() == dialogModel:
		add(overlay.DoKey+overlay.DoSave, "ctrl+s", "save for every conversation")
		add(overlay.DoKey+overlay.DoAccount, "ctrl+a", overlay.DoAccount)
	case s.ID() == dialogEffort:
		add(overlay.DoKey+overlay.DoSave, "ctrl+s", "save as default")
	case s.ID() == dialogResume:
		add(overlay.DoKey+"scope", "tab", "this folder or all")
	case fromAgent(s.ID()):
		add(overlay.DoKey+"away", "a", "away: let the model answer")
	}
	if closes {
		label := "cancel"
		switch {
		case s.ID() == dialogSetup:
			label = "later"
		case a.pick.onClose != nil:
			label = "back"
		}
		add(overlay.DoClose, "esc", label)
	}
	return out
}

const (
	dialogSetup    = "setup"
	setupDone      = "done:"
	setupTitle     = "Getting started"
	setupNothing   = "This opens once endmin runs in its daemon."
	setupOwnAccord = "Nothing to type here: this goes on once you are done on the page."
)

type setupState struct {
	listed         bool
	step, question string
	offered        bool
	kept           bool
	before         *setup.Step
	left           string
	last           string
}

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

func (a *App) openSetup() Cmd {
	if a.opts.Setup == nil {
		a.notice("info", setupNothing)
		return nil
	}
	a.setup = setupState{listed: true, offered: true}
	return a.drawSetup()
}

func (a *App) drawSetup() Cmd {
	if a.opts.Setup == nil || a.promptPending() {
		return nil
	}
	status := a.opts.Setup.Status()
	busy := a.overlay.Len() > 0 && !a.setupOnScreen()
	if a.setup.step == "" {
		for _, step := range status.Steps {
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
	a.closeSetup()
	a.setup.step, a.setup.question = "", ""
	if !ok {
		return nil
	}
	if step.State == setup.Done {
		a.notice("success", strings.TrimSuffix(step.Title+": "+step.Detail, ": "))
		if a.modelStatus().Lead == "" {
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

func (a *App) closeSetup() {
	if !a.setupOnScreen() {
		return
	}
	a.askSpec, a.pick = askHooks{}, pickState{}
	a.removeDialog(a.overlay.Top().ID())
}

func (a *App) listSetup(status setup.Status) {
	items := make([]overlay.DialogItem, 0, len(status.Steps)+1)
	next, needed := -1, false
	connecting := false
	for _, step := range status.Steps {
		if step.ID == steps.Models {
			connecting = step.State != setup.Done
		}
		if connecting && step.ID == steps.Lead && step.State != setup.Done {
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
		if step.State == setup.Todo && (next < 0 || must && !needed) {
			next, needed = len(items), must
		}
		items = append(items, overlay.DialogItem{ID: step.ID, Label: mark + " " + title, Detail: step.Detail, Doc: step.Why})
	}
	done := overlay.DialogItem{ID: setupDone, Label: "Start using endmin", Doc: "/setup brings this back any time."}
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
	if old, ok := a.overlay.Top().(*overlay.Selector); ok && old.ID() == dialogSetup {
		if sameItems(old.Items(), items) {
			return
		}
		if item, ok := old.Selected(); ok && a.setup.kept {
			cursor = item.ID
		}
	}
	a.closeSetup()
	a.chooseDialog(dialogSetup, setupTitle, items, false, true, func(item overlay.DialogItem) Cmd {
		if item.ID == setupDone {
			return a.leaveSetup()
		}
		a.setup.step, a.setup.question, a.setup.before = item.ID, "", nil
		if step, ok := a.setupOf(item.ID); ok {
			a.setup.before = &step
		}
		return a.toSetup(func(e *setup.Engine) error { return e.Start(item.ID) })
	})
	if sel, ok := a.overlay.Top().(*overlay.Selector); ok {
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

func sameItems(a, b []overlay.DialogItem) bool {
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

func (a *App) leaveSetup() Cmd {
	a.closeSetup()
	a.setup = setupState{offered: true}
	return a.toSetup(func(e *setup.Engine) error { return e.Seen() })
}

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

func (a *App) setupClosed() Cmd {
	if a.setup.step != "" {
		return a.quitStep()
	}
	return a.leaveSetup()
}

func (a *App) waitSetup(step setup.Step) {
	doing := step.Detail
	if doing == "" {
		doing = "One moment"
	}
	a.closeSetup()
	a.chooseDialog(dialogSetup, step.Title, nil, false, true, nil)
	if sel, ok := a.overlay.Top().(*overlay.Selector); ok {
		sel.SetEmpty(doing + "…")
	}
}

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
		items := make([]overlay.DialogItem, len(q.Options))
		for i, option := range q.Options {
			items[i] = overlay.DialogItem{ID: option.ID, Label: option.Label, Detail: option.Note, Doc: option.Doc, Group: option.Group}
		}
		a.chooseDialog(dialogSetup, q.Prompt, items, len(items) > 10, true, func(item overlay.DialogItem) Cmd { return answer(item.ID) })
		if sel, ok := a.overlay.Top().(*overlay.Selector); ok {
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
	if ask, ok := a.overlay.Top().(*overlay.Ask); ok {
		ask.SetErr(q.Error)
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

func (a *App) needsSetup() bool {
	if a.opts.Setup == nil || a.modelStatus().Lead != "" || len(a.models) > 0 {
		return false
	}
	status := a.opts.Setup.Status()
	return len(status.Steps) > 0 && !status.Ready
}

func (a *App) modelStep() string {
	if a.opts.Setup == nil {
		return ""
	}
	for _, step := range a.opts.Setup.Status().Steps {
		if (step.ID == steps.Models || step.ID == steps.Lead) && step.State != setup.Done {
			return step.ID
		}
	}
	return ""
}

func noModel(err error) bool {
	var none *core.ErrLeadModel
	return errors.As(err, &none) || errors.Is(err, core.ErrNoPrimaryModel)
}

type modelReadyMsg struct {
	task core.Task
	err  error
}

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
	msg.task.Model, msg.task.Pin = a.draft.model, a.draft.pin
	a.startPend = true
	return a.startTask(msg.task)
}
