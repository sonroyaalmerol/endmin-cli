package app

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	onPick func(DialogItem) Cmd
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

func (a *App) topSelector() *Selector {
	sel, _ := a.overlay.Top().(*Selector)
	return sel
}

func (a *App) selectorByID(id string) *Selector {
	sel, _ := a.overlay.Get(id).(*Selector)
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

func (a *App) choose(title string, items []DialogItem, filter bool, onPick func(DialogItem) Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, false, onPick)
}

func (a *App) chooseKeepID(id, title string, items []DialogItem, filter bool, onPick func(DialogItem) Cmd) {
	a.chooseDialog(id, title, items, filter, true, onPick)
}

func (a *App) chooseDialog(id, title string, items []DialogItem, filter, keep bool, onPick func(DialogItem) Cmd) {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.overlay.Clear()
	a.pick = pickState{onPick: onPick, keep: keep}
	a.overlay.Push(NewSelector(id, title, items, filter))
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
	a.overlay.Push(&Ask{id: dialogAsk, Prompt: state.prompt, Doc: state.doc, Hint: state.hint, Secret: state.secret, Link: state.link, Code: state.code, Initial: initial})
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

func (a *App) closedDialog(closed Dialog) Cmd {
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

func (a *App) selectedDialog(closed *Selector, value string) Cmd {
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
		if value == autoModelID {
			return a.applyAutoModel()
		}
		return a.applyModel(value)
	case id == dialogEffort:
		a.removeDialog(id)
		return a.applyEffort(value)
	case id == dialogWorkflow:
		a.removeDialog(id)
		return a.pickWorkflow(value)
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
			a.notice("error", "session is open in another endmin-cli")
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

// saveDefaultModel makes the selected model the head of the primary pool and
// keeps the rest of the pool as fallbacks.
func (a *App) saveDefaultModel(id string) Cmd {
	if id == autoModelID {
		return a.applyAutoModel()
	}
	apply := a.applyModel(id)
	svc := a.opts.Config
	if svc == nil {
		return Batch(apply, a.configUnavailable())
	}
	next := promoteModel(a.primaryChain(), id)
	if err := svc.SetChain(spec.Primary.String(), next); err != nil {
		a.notice("error", "models: "+err.Error())
		return Batch(apply)
	}
	a.notice("success", "saved as primary model")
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
	sel := NewSelector(dialogModel, modelSelectorTitle, a.modelSelectorItems(), true)
	a.overlay.Push(sel)
	sel.SetEmpty(a.modelSelectorEmpty())
	switch {
	case a.pinned != "":
		sel.SetCursorID(a.pinned)
	case a.model != "":
		sel.SetCursorID(a.model)
	}
}

// effortChoices are the current model's effort levels when its provider
// lists them, the usual ones otherwise, plus the active level if neither has
// it.
func (a *App) effortChoices() []string {
	choices := append([]string(nil), effortLevels...)
	base, _ := listedEffort(a.efforts, spec.NormalizeModelKey(a.model))
	if listed := a.efforts[base]; len(listed) > 0 {
		choices = slices.Clone(listed)
	}
	if a.effort == "" {
		return choices
	}
	for _, level := range choices {
		if level == a.effort {
			return choices
		}
	}
	return append(choices, a.effort)
}

func (a *App) openEffortSelector() {
	items := DialogItemsFromStrings(a.effortChoices())
	sel := NewSelector(dialogEffort, "Thinking", items, false)
	a.overlay.Push(sel)
	sel.SetCursorID(a.effort)
}

func (a *App) applyEffort(level string) Cmd {
	a.effort = level
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		if err := run.SetEffort(ctx, level); err != nil {
			return actionErrMsg{op: "effort", err: err}
		}
		return nil
	}
}

func (a *App) cycleEffort() Cmd {
	choices := a.effortChoices()
	index := -1
	for i, level := range choices {
		if level == a.effort {
			index = i
			break
		}
	}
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
	items := make([]DialogItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, DialogItem{ID: option.OptionID, Label: option.Name, Detail: option.Kind})
	}
	a.permPrompt = &prompt
	sel := NewSelector(permissionID+prompt.RequestID, ToolTitle(prompt.ToolCall), items, false)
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
		a.overlay.Push(&Ask{id: id, Prompt: request.Title, Doc: secretDoc, Secret: true})
	case "editor":
		a.overlay.Push(&Ask{id: id, Prompt: request.Title, Initial: request.Content, Long: true})
	default:
		a.overlay.Push(newQuestion(id, request))
	}
}

// newQuestion shows a select request the way a question reads: the question
// above numbered answers, and a last entry to type an answer when the asker
// accepts one.
func newQuestion(id string, request uiRequestData) *Selector {
	items := DialogItemsFromStrings(request.Options)
	if request.Other {
		items = append(items, DialogItem{ID: otherAnswerID, Label: otherAnswerLabel})
	}
	s := NewSelector(id, questionTitle, items, false)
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
